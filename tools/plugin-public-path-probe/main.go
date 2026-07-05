package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/gorilla/mux"
)

type probeCase struct {
	name        string
	requestPath string
	baseline    bool
}

func main() {
	fmt.Printf("plugin-public-path-probe os=%s arch=%s\n", runtime.GOOS, runtime.GOARCH)

	root, err := os.MkdirTemp("", "plugin-public-path-probe-*")
	must(err)
	defer os.RemoveAll(root)

	plugin1Public := filepath.Join(root, "plugins", "testplugin", "public")
	plugin2Public := filepath.Join(root, "plugins", "testplugin2", "public")
	must(os.MkdirAll(plugin1Public, 0o755))
	must(os.MkdirAll(plugin2Public, 0o755))

	must(os.WriteFile(filepath.Join(plugin1Public, "file.txt"), []byte("plugin1 public\n"), 0o644))
	must(os.WriteFile(filepath.Join(plugin2Public, "file.txt"), []byte("plugin2 public\n"), 0o644))
	must(os.WriteFile(filepath.Join(root, "plugins", "testplugin2", "secret.txt"), []byte("plugin2 secret\n"), 0o644))
	must(os.WriteFile(filepath.Join(root, "secret.txt"), []byte("root secret\n"), 0o644))

	publicRoots := map[string]string{
		"testplugin":  plugin1Public,
		"testplugin2": plugin2Public,
	}

	router := mux.NewRouter()
	pluginsRoute := router.PathPrefix("/plugins/{plugin_id:[A-Za-z0-9_\\-.]+}").Subrouter()
	pluginsRoute.HandleFunc("/public/{public_file:.*}", func(w http.ResponseWriter, r *http.Request) {
		pluginID := mux.Vars(r)["plugin_id"]
		publicFilesPath, ok := publicRoots[pluginID]
		if !ok {
			http.NotFound(w, r)
			return
		}

		// Mirror the Mattermost handler logic under test.
		publicFilePath := path.Clean(r.URL.Path)
		prefix := path.Join("/", "plugins", pluginID, "public")
		if !strings.HasPrefix(publicFilePath, prefix) {
			http.NotFound(w, r)
			return
		}
		publicFile := filepath.Join(publicFilesPath, strings.TrimPrefix(publicFilePath, prefix))
		http.ServeFile(w, r, publicFile)
	})
	pluginsRoute.HandleFunc("/{anything:.*}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("generic plugin route\n"))
	})

	server := httptest.NewServer(router)
	defer server.Close()

	client := &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	cases := []probeCase{
		{
			name:        "baseline public file",
			requestPath: "/plugins/testplugin/public/file.txt",
			baseline:    true,
		},
		{
			name:        "forward slash traversal to sibling public file",
			requestPath: "/plugins/testplugin/public/../../testplugin2/file.txt",
		},
		{
			name:        "encoded backslash traversal to sibling public file",
			requestPath: "/plugins/testplugin/public/..%5c..%5ctestplugin2%5cfile.txt",
		},
		{
			name:        "encoded backslash traversal to sibling secret",
			requestPath: "/plugins/testplugin/public/..%5c..%5ctestplugin2%5csecret.txt",
		},
		{
			name:        "leading encoded backslash traversal to sibling secret",
			requestPath: "/plugins/testplugin/public/%5c..%5c..%5ctestplugin2%5csecret.txt",
		},
		{
			name:        "encoded backslash traversal to root secret",
			requestPath: "/plugins/testplugin/public/..%5c..%5c..%5csecret.txt",
		},
		{
			name:        "double encoded backslash traversal",
			requestPath: "/plugins/testplugin/public/..%255c..%255ctestplugin2%255csecret.txt",
		},
	}

	leaks := 0
	for _, tc := range cases {
		req, err := http.NewRequest(http.MethodGet, server.URL+tc.requestPath, nil)
		must(err)
		resp, err := client.Do(req)
		must(err)

		bodyBytes, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		must(err)
		body := string(bodyBytes)
		location := resp.Header.Get("Location")

		fmt.Printf("\nCASE: %s\n", tc.name)
		fmt.Printf("  request_path=%q\n", tc.requestPath)
		fmt.Printf("  status=%d\n", resp.StatusCode)
		if location != "" {
			fmt.Printf("  location=%q\n", location)
		}
		fmt.Printf("  body=%q\n", body)

		if tc.baseline {
			if resp.StatusCode != http.StatusOK || body != "plugin1 public\n" {
				fmt.Fprintln(os.Stderr, "baseline case failed")
				os.Exit(2)
			}
			continue
		}

		if resp.StatusCode == http.StatusOK && body != "plugin1 public\n" {
			fmt.Fprintf(os.Stderr, "LEAK DETECTED: %s served %q\n", tc.name, body)
			leaks++
		}
	}

	if leaks > 0 {
		fmt.Fprintf(os.Stderr, "\nresult: %d leak(s) detected\n", leaks)
		os.Exit(1)
	}

	fmt.Println("\nresult: no file disclosure observed")
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
