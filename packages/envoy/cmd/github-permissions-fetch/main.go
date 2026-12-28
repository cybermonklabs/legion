package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const (
	docsPath = "/github/docs/"
	dataPath = "/src/github-apps/data/fpt-2022-11-28/server-to-server-permissions.json"
)

func main() {
	client := &http.Client{Timeout: 30 * time.Second}
	if err := run(context.Background(), os.Args[1:], client, "https://raw.githubusercontent.com", "internal/cipher/ghreqtype/data", time.Now); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, client *http.Client, origin, dir string, now func() time.Time) error {
	flags := flag.NewFlagSet("github-permissions-fetch", flag.ContinueOnError)
	commit := flags.String("commit", "", "full commit SHA from github/docs")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if _, err := hex.DecodeString(*commit); len(*commit) != 40 || err != nil || flags.NArg() != 0 {
		return errors.New("from packages/envoy, run: go run ./cmd/github-permissions-fetch --commit <40-digit GitHub Docs commit SHA>")
	}

	url := origin + docsPath + *commit + dataPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch %s: %s", url, res.Status)
	}
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return fmt.Errorf("read %s: %w", url, err)
	}
	var table map[string]struct{ Permissions []json.RawMessage }
	if err := json.Unmarshal(data, &table); err != nil {
		return fmt.Errorf("decode %s: %w", url, err)
	}
	if len(table) == 0 {
		return fmt.Errorf("%s has no permission keys", url)
	}
	for key, entry := range table {
		if len(entry.Permissions) == 0 {
			return fmt.Errorf("%s has no rows under permission %q", url, key)
		}
	}

	source := fmt.Sprintf(`# GitHub App installation-token permissions

Unmodified copy of [GitHub Docs' permission table](%s) at commit %s.
SHA-256: `+"`%x`"+`.
Read on %s (UTC).
GitHub Docs content is licensed under [Creative Commons Attribution 4.0 International (CC-BY-4.0)](https://creativecommons.org/licenses/by/4.0/).
See [GitHub Docs' license notice](https://github.com/github/docs/blob/%s/README.md#license).

To update this copy and its attribution, run from `+"`packages/envoy`"+`:

`+"```sh"+`
go run ./cmd/github-permissions-fetch --commit <sha>
`+"```"+`
`, url, *commit, sha256.Sum256(data), now().UTC().Format(time.DateOnly), *commit)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "server-to-server-permissions.json"), data, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "SOURCE.md"), []byte(source), 0o644)
}
