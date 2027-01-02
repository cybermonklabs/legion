package workspace

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/stockgit"
)

type OriginTips func(ctx context.Context, repository ghrepo.Repository) (map[string]bool, error)

const originTipsAnswerBytes = 32 << 20

const originTipsTimeout = time.Minute

var originTransport = http.DefaultTransport.(*http.Transport).Clone()

func NewOriginTips(start procgroup.Starter, origin GitOrigin, ca []byte, token func(ctx context.Context, repository ghrepo.Repository) (string, error)) (OriginTips, error) {
	transport := originTransport.Clone()
	if len(ca) > 0 {
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(ca) {
			return nil, errors.New("the git origin's CA bundle holds no PEM certificate")
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context, repository ghrepo.Repository) (map[string]bool, error) {
		ctx, cancel := context.WithTimeout(ctx, originTipsTimeout)
		defer cancel()
		secret, err := token(ctx, repository)
		if err != nil {
			return nil, fmt.Errorf("read origin's refs of %s: mint its token: %w", repository, err)
		}
		url := origin.URL(repository)
		refs, err := lsRefs(ctx, client, url, secret)
		if err != nil {
			return nil, fmt.Errorf("read origin's refs of %s: %s", repository, scrubToken(err.Error(), secret))
		}
		if refs.hasNotes {
			if err := readOriginNotes(ctx, start, url, secret, ca, refs.format, refs.tips); err != nil {
				return refs.tips, fmt.Errorf("read origin's notes of %s: %s", repository, scrubToken(err.Error(), secret))
			}
		}
		return refs.tips, nil
	}, nil
}

func readOriginNotes(ctx context.Context, start procgroup.Starter, url, token string, ca []byte, format string, held map[string]bool) error {
	dir, err := os.MkdirTemp("", "legion-origin-notes-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	env := slices.Concat(isolatedGitConfig, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_TERMINAL_PROMPT=0"})
	started := time.Now()
	deadline, _ := ctx.Deadline()
	budget := deadline.Sub(started)
	run := func(env []string, args ...string) (string, error) {
		return RunCommand(ctx, start, budget, started, env, dir, nil, args)
	}
	if _, err := run(env, "git", "init", "--bare", "--quiet", "--template=", "--object-format="+format); err != nil {
		return err
	}
	remote := stockgit.Remote{URL: url, Token: token}
	if len(ca) > 0 {
		remote.CAFile = filepath.Join(dir, "origin-ca.pem")
		if err := os.WriteFile(remote.CAFile, ca, 0o600); err != nil {
			return err
		}
	}
	auth, err := remote.Env(env)
	if err != nil {
		return err
	}
	fetch := remote.FetchArgs([]string{"--quiet", "--no-tags", "--no-auto-maintenance", "--filter=tree:0"}, "refs/notes/*:refs/notes/*")
	if _, err := run(auth, append([]string{"git"}, fetch...)...); err != nil {
		return err
	}
	out, err := run(env, "git", "--no-lazy-fetch", "rev-list", "--all")
	if err != nil {
		return err
	}
	for id := range strings.SplitSeq(out, "\n") {
		if id != "" {
			held[id] = true
		}
	}
	return nil
}

type originRefs struct {
	tips     map[string]bool
	hasNotes bool
	format   string
}

var lsRefsArguments = "0001" + pktLine("peel\n") +
	pktLine("ref-prefix refs/heads/\n") + pktLine("ref-prefix refs/tags/\n") +
	pktLine("ref-prefix refs/notes/\n") + "0000"

func lsRefs(ctx context.Context, client *http.Client, url, token string) (originRefs, error) {
	format, err := originObjectFormat(ctx, client, url, token)
	if err != nil {
		return originRefs{}, err
	}
	command := pktLine("command=ls-refs\n")
	if format != "" {
		command += pktLine("object-format=" + format + "\n")
	}
	body, err := originResponse(ctx, client, http.MethodPost, url+"/git-upload-pack", token, strings.NewReader(command+lsRefsArguments))
	if err != nil {
		return originRefs{}, err
	}
	defer func() { _ = body.Close() }()
	return lsRefsAnswer(io.LimitReader(body, originTipsAnswerBytes), format)
}

func originObjectFormat(ctx context.Context, client *http.Client, url, token string) (string, error) {
	body, err := originResponse(ctx, client, http.MethodGet, url+"/info/refs?service=git-upload-pack", token, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = body.Close() }()
	reader := bufio.NewReader(io.LimitReader(body, originTipsAnswerBytes))
	line, flush, err := readPktLine(reader)
	if err != nil {
		return "", err
	}
	if !flush && line == "# service=git-upload-pack" {
		_, flush, err = readPktLine(reader)
		if err != nil {
			return "", err
		}
		if !flush {
			return "", errors.New("origin's service announcement did not end with a flush")
		}
		line, flush, err = readPktLine(reader)
		if err != nil {
			return "", err
		}
	}
	if flush || line != "version 2" {
		return "", fmt.Errorf("origin answered %q, not protocol v2", line)
	}
	format, hasRefs := "", false
	for {
		line, flush, err := readPktLine(reader)
		switch {
		case err != nil:
			return "", err
		case flush:
			if !hasRefs {
				return "", errors.New("origin did not advertise the ls-refs command")
			}
			return format, nil
		}
		if message, failed := strings.CutPrefix(line, "ERR "); failed {
			return "", fmt.Errorf("origin answered an error: %s", strings.TrimSpace(message))
		}
		name, value, _ := strings.Cut(line, "=")
		switch name {
		case "ls-refs":
			hasRefs = true
		case "object-format":
			if _, ok := commitid.HexLength(value); !ok {
				return "", fmt.Errorf("origin advertised unsupported object format %q", value)
			}
			if format != "" && format != value {
				return "", errors.New("origin advertised conflicting object formats")
			}
			format = value
		}
	}
}

func originResponse(ctx context.Context, client *http.Client, method, url, token string, body io.Reader) (io.ReadCloser, error) {
	request, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/x-git-upload-pack-request")
		request.Header.Set("Accept", "application/x-git-upload-pack-result")
	} else {
		request.Header.Set("Accept", "application/x-git-upload-pack-advertisement")
	}
	request.Header.Set("Git-Protocol", "version=2")
	request.SetBasicAuth("x-access-token", token)
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, fmt.Errorf("origin answered %s", response.Status)
	}
	return response.Body, nil
}

func lsRefsAnswer(answer io.Reader, format string) (originRefs, error) {
	reader := bufio.NewReader(answer)
	if format == "" {
		format = commitid.SHA1
	}
	refs := originRefs{tips: map[string]bool{}, format: format}
	for {
		line, flush, err := readPktLine(reader)
		switch {
		case err != nil:
			return originRefs{}, err
		case flush:
			return refs, nil
		}
		if message, failed := strings.CutPrefix(line, "ERR "); failed {
			return originRefs{}, fmt.Errorf("origin answered an error: %s", strings.TrimSpace(message))
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || commitid.FormatName(fields[0]) != format {
			return originRefs{}, fmt.Errorf("origin answered %q, which is not a ref", line)
		}
		isNote := strings.HasPrefix(fields[1], "refs/notes/")
		if !isNote && !strings.HasPrefix(fields[1], "refs/heads/") && !strings.HasPrefix(fields[1], "refs/tags/") {
			continue
		}
		refs.hasNotes = refs.hasNotes || isNote
		refs.tips[strings.Clone(fields[0])] = true
		for _, attribute := range fields[2:] {
			if peeled, ok := strings.CutPrefix(attribute, "peeled:"); ok {
				if commitid.FormatName(peeled) != format {
					return originRefs{}, fmt.Errorf("origin answered %q, whose peeled tag is not an object id", line)
				}
				refs.tips[strings.Clone(peeled)] = true
			}
		}
	}
}

func readPktLine(reader *bufio.Reader) (string, bool, error) {
	var header [4]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return "", false, fmt.Errorf("origin's answer ended before its flush: %w", err)
	}
	length, err := strconv.ParseUint(string(header[:]), 16, 16)
	switch {
	case err != nil:
		return "", false, fmt.Errorf("origin answered %q, which is not a pkt-line length", header)
	case length == 0:
		return "", true, nil
	case length < 4:
		return "", false, fmt.Errorf("origin answered the special pkt-line %q inside its list of refs", header)
	}
	payload := make([]byte, length-4)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return "", false, fmt.Errorf("origin's answer ended before its flush: %w", err)
	}
	return strings.TrimSuffix(string(payload), "\n"), false, nil
}

func pktLine(payload string) string {
	return fmt.Sprintf("%04x%s", len(payload)+4, payload)
}
