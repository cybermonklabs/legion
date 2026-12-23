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

	"github.com/cybermonklabs/legion/packages/daemon/stockgit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// OriginTips reads the object ids at the tips of origin's branches and tags and the commits
// reachable from its notes refs. It includes an annotated tag's commit beside the tag. The workspace
// counts as work only what the pod clone's own view of origin does not hold (WorkRevset), and that
// view is the clone's last fetch, which never brings a branch outside the clone's refspecs and
// misses every ref pushed since: a push such as `git push origin <commit>:refs/tags/<name>` writes
// no ref in the clone. The sandbox runtime checks listed work against this set. A failed refs
// request returns no set; a failed notes fetch returns the verified ref tips with the error.
type OriginTips func(ctx context.Context, repository ghrepo.Repository) (map[string]bool, error)

// originTipsAnswerBytes is the most of origin's answer the read takes. One ref is a line of at most
// a few hundred bytes, and GitHub answers a repository of about 20,000 branches and tags in 1.6 MB,
// so a longer answer, about 20 times that, is an origin gone wrong, refused before it fills the
// daemon's memory.
const originTipsAnswerBytes = 32 << 20

// originTipsTimeout bounds one read of origin's refs, the request and its whole
// answer, within whatever bound the caller's context holds: GitHub answers a repository of about
// 20,000 branches and tags in under a second.
const originTipsTimeout = time.Minute

// originTransport is the transport each OriginTips clones: http.DefaultTransport as the process
// started, read in a package variable's initializer as bucketClient reads it, since a test binary
// puts it under a type of its own before its tests run (envoy's testtransport.Install).
var originTransport = http.DefaultTransport.(*http.Transport).Clone()

// NewOriginTips is the OriginTips of origin: one git protocol v2 ls-refs request (POST
// <origin.URL(repository)>/git-upload-pack, gitprotocol-v2's `command=ls-refs` with `peel` and the
// prefixes refs/heads/, refs/tags/ and refs/notes/), over https, with the token for the repository
// presented over Basic auth as GitHub's x-access-token, as every transfer of the daemon's presents
// it. ca is the PEM bundle the origin's https is trusted by, in place of the system's roots, as git
// trusts http.<Base>/.sslCAInfo for origin's base alone (GitOrigin.CAPair); nil is the system's
// roots, git's own trust. The client talks to origin alone, so the bundle reaches no other host. A
// redirect is not followed: it is a status other than 200, so the read fails rather than send the
// token on. When origin advertises notes, a fetch in a daemon-owned scratch repository reads
// their ancestry (readOriginNotes), without relying on configuration or objects from the pod.
// The caller supplies the process starter for those commands, as it does for other workspace commands.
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
		refs, err := lsRefs(ctx, client, url+"/git-upload-pack", secret)
		if err != nil {
			return nil, fmt.Errorf("read origin's refs of %s: %w", repository, err)
		}
		if refs.hasNotes {
			if err := readOriginNotes(ctx, start, url, secret, ca, refs.tips); err != nil {
				return refs.tips, fmt.Errorf("read origin's notes of %s: %w", repository, err)
			}
		}
		return refs.tips, nil
	}, nil
}

// readOriginNotes adds the commits reached by origin's notes refs to held. The scratch repository
// contains no pod data. Fetch only notes, not tags or branch history, and request no trees.
func readOriginNotes(ctx context.Context, start procgroup.Starter, url, token string, ca []byte, held map[string]bool) error {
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
	if _, err := run(env, "git", "init", "--bare", "--quiet", "--template="); err != nil {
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
}

// lsRefsRequest asks for branch, tag and notes refs, peeling annotated tags to their commits.
var lsRefsRequest = pktLine("command=ls-refs\n") + "0001" + pktLine("peel\n") +
	pktLine("ref-prefix refs/heads/\n") + pktLine("ref-prefix refs/tags/\n") +
	pktLine("ref-prefix refs/notes/\n") + "0000"

// lsRefs posts the ls-refs request to url with token and answers the commit of every ref origin
// lists (lsRefsAnswer).
func lsRefs(ctx context.Context, client *http.Client, url, token string) (originRefs, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(lsRefsRequest))
	if err != nil {
		return originRefs{}, err
	}
	request.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	request.Header.Set("Accept", "application/x-git-upload-pack-result")
	request.Header.Set("Git-Protocol", "version=2")
	request.SetBasicAuth("x-access-token", token)
	response, err := client.Do(request)
	if err != nil {
		return originRefs{}, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return originRefs{}, fmt.Errorf("origin answered %s", response.Status)
	}
	return lsRefsAnswer(io.LimitReader(response.Body, originTipsAnswerBytes))
}

// lsRefsAnswer reads an ls-refs answer: one pkt-line for each ref, `<id> <name>` and, for an
// annotated tag, ` peeled:<id>`, then a flush. It answers the object id of each branch, tag or
// notes ref and each peeled tag's commit. A server may list refs outside the requested prefixes
// (gitprotocol-v2's ref-prefix), such as GitHub's refs/pull/<n>/head; the read ignores them.
// An ERR line, a line that is no ref, and an answer that ends
// before its flush are errors, so a cut connection never passes for an origin with fewer refs. Each
// id is copied out of its line, so the set holds the ids alone.
func lsRefsAnswer(answer io.Reader) (originRefs, error) {
	reader := bufio.NewReader(answer)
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
		if len(fields) < 2 || !objectID(fields[0]) {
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
				if !objectID(peeled) {
					return originRefs{}, fmt.Errorf("origin answered %q, whose peeled tag is not an object id", line)
				}
				refs.tips[strings.Clone(peeled)] = true
			}
		}
	}
}

// readPktLine reads one pkt-line: four hexadecimal digits of length, which counts themselves, then
// the payload. It answers the payload, or flush for 0000; any other length under 4 (a delimiter or
// a response end) has no place in an ls-refs answer and is an error, and so is an answer that ends
// before a line does.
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

// pktLine is payload as one pkt-line: its length with the four digits that hold it, in
// hexadecimal, then payload.
func pktLine(payload string) string {
	return fmt.Sprintf("%04x%s", len(payload)+4, payload)
}

// objectID is whether value is a git object id: 40 lowercase hexadecimal digits, or 64 for a
// repository of SHA-256 objects.
func objectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
