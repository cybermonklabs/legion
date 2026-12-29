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

	"github.com/sjawhar/envoy/commitid"

	"github.com/cybermonklabs/legion/packages/daemon/stockgit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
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
		refs, format, err := originsRefs(ctx, client, url, secret)
		if err != nil {
			return nil, fmt.Errorf("read origin's refs of %s: %w", repository, err)
		}
		if refs.hasNotes {
			if err := readOriginNotes(ctx, start, url, secret, ca, format, refs.tips); err != nil {
				return refs.tips, fmt.Errorf("read origin's notes of %s: %w", repository, err)
			}
		}
		return refs.tips, nil
	}, nil
}

func originsRefs(ctx context.Context, client *http.Client, url, token string) (refs originRefs, format string, err error) {
	refs, first := lsRefs(ctx, client, url+"/git-upload-pack", token, "")
	if first == nil || ctx.Err() != nil {
		return refs, "", first
	}
	format, err = advertisedFormat(ctx, client, url, token)
	if err != nil {
		return originRefs{}, "", errors.Join(first, err)
	}
	if format == "" || format == commitid.SHA1.Name() {
		return originRefs{}, "", first
	}
	if refs, err = lsRefs(ctx, client, url+"/git-upload-pack", token, format); err != nil {
		return originRefs{}, "", errors.Join(first, err)
	}
	return refs, format, nil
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
	initArgs := []string{"git", "init", "--bare", "--quiet", "--template="}
	if format != "" {
		initArgs = append(initArgs, "--object-format="+format)
	}
	if _, err := run(env, initArgs...); err != nil {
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

func advertisedFormat(ctx context.Context, client *http.Client, url, token string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/info/refs?service=git-upload-pack", nil)
	if err != nil {
		return "", err
	}
	return askOrigin(client, request, token, func(reader *bufio.Reader) (string, error) {
		line, _, err := readPktLine(reader)
		if err != nil {
			return "", err
		}
		if line == "# service=git-upload-pack" {
			_, flush, err := readPktLine(reader)
			if err != nil {
				return "", err
			}
			if !flush {
				return "", errors.New("origin's capability advertisement holds no flush after its service line")
			}
			if line, _, err = readPktLine(reader); err != nil {
				return "", err
			}
		}
		if line != "version 2" {
			return "", fmt.Errorf("origin answered %q in place of git protocol version 2's capability advertisement", line)
		}
		format := ""
		for {
			line, flush, err := readPktLine(reader)
			switch {
			case err != nil:
				return "", err
			case flush:
				return format, nil
			}
			if name, ok := strings.CutPrefix(line, "object-format="); ok {
				if _, known := commitid.FormatNamed(name); !known {
					return "", fmt.Errorf("origin stores the repository in the object format %q, which Legion does not work", name)
				}
				format = name
			}
		}
	})
}

type originRefs struct {
	tips     map[string]bool
	hasNotes bool
}

func lsRefsRequest(format string) string {
	request := pktLine("command=ls-refs\n")
	if format != "" {
		request += pktLine("object-format=" + format + "\n")
	}
	return request + "0001" + pktLine("peel\n") + pktLine("ref-prefix refs/heads/\n") + pktLine("ref-prefix refs/tags/\n") +
		pktLine("ref-prefix refs/notes/\n") + "0000"
}

func lsRefs(ctx context.Context, client *http.Client, url, token, format string) (originRefs, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(lsRefsRequest(format)))
	if err != nil {
		return originRefs{}, err
	}
	request.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	request.Header.Set("Accept", "application/x-git-upload-pack-result")
	return askOrigin(client, request, token, lsRefsAnswer)
}

func askOrigin[T any](client *http.Client, request *http.Request, token string, read func(*bufio.Reader) (T, error)) (T, error) {
	var none T
	request.Header.Set("Git-Protocol", "version=2")
	request.SetBasicAuth("x-access-token", token)
	response, err := client.Do(request)
	if err != nil {
		return none, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return none, fmt.Errorf("origin answered %s %s with %s", request.Method, request.URL.Path, response.Status)
	}
	return read(bufio.NewReader(io.LimitReader(response.Body, originTipsAnswerBytes)))
}

func lsRefsAnswer(reader *bufio.Reader) (originRefs, error) {
	refs := originRefs{tips: map[string]bool{}}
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
		if len(fields) < 2 || !commitid.Valid(fields[0]) {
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
				if !commitid.Valid(peeled) {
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
		return "", false, fmt.Errorf("origin answered the special pkt-line %q, which its answer holds no place for", header)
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
