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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// OriginTips reads what origin holds of a repository now: the commit each of its branches and tags
// names, an annotated tag's commit beside the tag, as a set of commit ids. The workspace read
// counts as work only what the pod clone's own view of origin does not hold (WorkRevset), and that
// view is the clone's last fetch, which never brings a branch outside the clone's refspecs and
// misses every ref pushed since: a push such as `git push origin <commit>:refs/tags/<name>` writes
// no ref in the clone. The daemon weighs the read's answer against this read of origin, made when
// it weighs it (internal/runtime/sandbox's leaveOutOriginHeld). An error is never a partial set.
type OriginTips func(ctx context.Context, repository ghrepo.Repository) (map[string]bool, error)

const originTipsAnswerBytes = 32 << 20

const originTipsTimeout = time.Minute

var originTransport = http.DefaultTransport.(*http.Transport).Clone()

// NewOriginTips is the OriginTips of origin: one git protocol v2 ls-refs request (POST
// <origin.URL(repository)>/git-upload-pack, gitprotocol-v2's `command=ls-refs` with `peel` and the
// prefixes refs/heads/ and refs/tags/), over https, with the token token answers for the repository
// presented over Basic auth as GitHub's x-access-token, as every transfer of the daemon's presents
// it. ca is the PEM bundle the origin's https is trusted by, in place of the system's roots, as git
// trusts http.<Base>/.sslCAInfo for origin's base alone (GitOrigin.CAPair); nil is the system's
// roots, git's own trust. The client talks to origin alone, so the bundle reaches no other host. A
// redirect is not followed: it is a status other than 200, so the read fails rather than send the
// token on. The read runs no git, so a daemon that runs none of its own, as the Kubernetes runtime's
// does not, needs none.
func NewOriginTips(origin GitOrigin, ca []byte, token func(ctx context.Context, repository ghrepo.Repository) (string, error)) (OriginTips, error) {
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
			return nil, fmt.Errorf("read origin's branches and tags of %s: mint its token: %w", repository, err)
		}
		tips, err := lsRefs(ctx, client, origin.URL(repository)+"/git-upload-pack", secret)
		if err != nil {
			return nil, fmt.Errorf("read origin's branches and tags of %s: %w", repository, err)
		}
		return tips, nil
	}, nil
}

var lsRefsRequest = pktLine("command=ls-refs\n") + "0001" + pktLine("peel\n") +
	pktLine("ref-prefix refs/heads/\n") + pktLine("ref-prefix refs/tags/\n") + "0000"

func lsRefs(ctx context.Context, client *http.Client, url, token string) (map[string]bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(lsRefsRequest))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	request.Header.Set("Accept", "application/x-git-upload-pack-result")
	request.Header.Set("Git-Protocol", "version=2")
	request.SetBasicAuth("x-access-token", token)
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("origin answered %s", response.Status)
	}
	return lsRefsAnswer(io.LimitReader(response.Body, originTipsAnswerBytes))
}

func lsRefsAnswer(answer io.Reader) (map[string]bool, error) {
	reader := bufio.NewReader(answer)
	tips := map[string]bool{}
	for {
		line, flush, err := readPktLine(reader)
		switch {
		case err != nil:
			return nil, err
		case flush:
			return tips, nil
		}
		if message, failed := strings.CutPrefix(line, "ERR "); failed {
			return nil, fmt.Errorf("origin answered an error: %s", strings.TrimSpace(message))
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || !objectID(fields[0]) {
			return nil, fmt.Errorf("origin answered %q, which is not a ref", line)
		}
		if !strings.HasPrefix(fields[1], "refs/heads/") && !strings.HasPrefix(fields[1], "refs/tags/") {
			continue
		}
		tips[strings.Clone(fields[0])] = true
		for _, attribute := range fields[2:] {
			if peeled, ok := strings.CutPrefix(attribute, "peeled:"); ok {
				if !objectID(peeled) {
					return nil, fmt.Errorf("origin answered %q, whose peeled tag is not an object id", line)
				}
				tips[strings.Clone(peeled)] = true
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
