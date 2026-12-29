package stockgit

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type Remote struct {
	URL    string
	Token  string
	CAFile string
}

func (r Remote) Env(env []string) ([]string, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	count := 0
	out := make([]string, 0, len(env)+5)
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "GIT_CONFIG_COUNT="); ok {
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 0 {
				return nil, fmt.Errorf("GIT_CONFIG_COUNT is %q, not a count of configuration pairs", value)
			}
			count = parsed
			continue
		}
		out = append(out, entry)
	}
	pairs := [][2]string{
		{"http." + r.URL + ".extraHeader", "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+r.Token))},
		{"http." + r.URL + ".followRedirects", "false"},
	}
	if r.CAFile != "" {
		pairs = append(pairs, [2]string{"http." + r.URL + ".sslCAInfo", r.CAFile})
	}
	out = append(out, "GIT_CONFIG_COUNT="+strconv.Itoa(count+len(pairs)))
	for offset, pair := range pairs {
		index := strconv.Itoa(count + offset)
		out = append(out, "GIT_CONFIG_KEY_"+index+"="+pair[0], "GIT_CONFIG_VALUE_"+index+"="+pair[1])
	}
	return out, nil
}

func (r Remote) FetchArgs(options []string, refspecs ...string) []string {
	args := append([]string{"fetch"}, options...)
	return append(append(args, r.URL), refspecs...)
}

func (r Remote) Fetch(ctx context.Context, dir string, env []string, options []string, refspecs ...string) error {
	withCredential, err := r.Env(env)
	if err != nil {
		return err
	}
	args := r.FetchArgs(options, refspecs...)
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = withCredential
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (r Remote) check() error {
	u, err := url.Parse(r.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("the git server's address must be an https:// URL with a host and no user information")
	}
	if r.Token == "" {
		return errors.New("the git server needs a GitHub token")
	}
	if r.CAFile != "" && !filepath.IsAbs(r.CAFile) {
		return fmt.Errorf("the git server's CA file must be an absolute path (got %q)", r.CAFile)
	}
	return nil
}
