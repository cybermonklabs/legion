// Package hookstest serves the hook inventory's reference pages and captured refusal.
package hookstest

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strings"
)

// Handler serves two repository hook lists and one organization hook list.
// Hello-World's two reference pages are deliberately swapped: the hook addressed
// elsewhere is first, and the receiver hook is second, so missing a next link loses
// a matching hook. The fixture bytes are unchanged; Link names this server instead.
// Spoon-Knife has no hooks. Refuse names a repository ("owner/repo") or organization ("org") that answers its captured 403.
func Handler(fixtures fs.FS, refuse string) (http.Handler, error) {
	first, err := fs.ReadFile(fixtures, "repos-hooks-2.json")
	if err != nil {
		return nil, err
	}
	second, err := fs.ReadFile(fixtures, "repos-hooks-1.json")
	if err != nil {
		return nil, err
	}
	organization, err := fs.ReadFile(fixtures, "orgs-hooks.json")
	if err != nil {
		return nil, err
	}
	readRefusal := func(name string) (http.Header, int, []byte, error) {
		raw, err := fs.ReadFile(fixtures, name)
		if err != nil {
			return nil, 0, nil, err
		}
		resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
		if err != nil {
			return nil, 0, nil, fmt.Errorf("read captured refusal %s: %w", name, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, 0, nil, err
		}
		return resp.Header, resp.StatusCode, body, nil
	}
	repoHdr, repoCode, repoRefusal, err := readRefusal("repos-hooks-403.txt")
	if err != nil {
		return nil, err
	}
	orgHdr, orgCode, orgRefusal, err := readRefusal("orgs-hooks-403.txt")
	if err != nil {
		return nil, err
	}
	writeRefusal := func(w http.ResponseWriter, hdr http.Header, code int, body []byte) {
		for key, values := range hdr {
			w.Header()[key] = values
		}
		w.WriteHeader(code)
		_, _ = w.Write(body)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if refuse != "" {
			if strings.Contains(refuse, "/") && r.URL.Path == "/repos/"+refuse+"/hooks" {
				writeRefusal(w, repoHdr, repoCode, repoRefusal)
				return
			}
			if !strings.Contains(refuse, "/") && r.URL.Path == "/orgs/"+refuse+"/hooks" {
				writeRefusal(w, orgHdr, orgCode, orgRefusal)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		base := scheme + "://" + r.Host + "/repositories/1300192/hooks?per_page=1&page="
		switch r.URL.Path {
		case "/repos/octocat/Hello-World/hooks", "/repositories/1300192/hooks":
			if r.URL.Query().Get("page") == "2" {
				w.Header().Set("Link", "<"+base+"1>; rel=\"prev\", <"+base+"1>; rel=\"first\"")
				_, _ = w.Write(second)
				return
			}
			w.Header().Set("Link", "<"+base+"2>; rel=\"next\", <"+base+"2>; rel=\"last\"")
			_, _ = w.Write(first)
		case "/repos/octocat/Spoon-Knife/hooks":
			_, _ = io.WriteString(w, "[]\n")
		case "/orgs/octocat/hooks":
			_, _ = w.Write(organization)
		default:
			http.NotFound(w, r)
		}
	}), nil
}
