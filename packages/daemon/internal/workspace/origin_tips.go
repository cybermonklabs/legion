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

	"github.com/sjawhar/envoy/commitid"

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

// originTipsAnswerBytes is the most of origin's answer the read takes. One ref is a line of at most
// a few hundred bytes, and GitHub answers a repository of about 20,000 branches and tags in 1.6 MB,
// so a longer answer, about 20 times that, is an origin gone wrong, refused before it fills the
// daemon's memory.
const originTipsAnswerBytes = 32 << 20

// originTipsTimeout bounds one read of origin's branches and tags, the request and its whole
// answer, within whatever bound the caller's context holds: GitHub answers a repository of about
// 20,000 branches and tags in under a second.
const originTipsTimeout = time.Minute

// originTransport is the transport each OriginTips clones: http.DefaultTransport as the process
// started, read in a package variable's initializer as bucketClient reads it, since a test binary
// puts it under a type of its own before its tests run (envoy's testtransport.Install).
var originTransport = http.DefaultTransport.(*http.Transport).Clone()

// NewOriginTips is the OriginTips of origin: git protocol v2's capability advertisement (GET
// <origin.URL(repository)>/info/refs?service=git-upload-pack), for the object format origin stores
// the repository in, then one ls-refs request (POST <origin.URL(repository)>/git-upload-pack,
// gitprotocol-v2's `command=ls-refs` in that format, with `peel` and the prefixes refs/heads/ and
// refs/tags/), over https, with the token token answers for the repository presented over Basic
// auth as GitHub's x-access-token, as every transfer of the daemon's presents it. ca is the PEM
// bundle the origin's https is trusted by, in place of the system's roots, as git trusts
// http.<Base>/.sslCAInfo for origin's base alone (GitOrigin.CAPair); nil is the system's roots,
// git's own trust. The client talks to origin alone, so the bundle reaches no other host. A
// redirect is not followed: it is a status other than 200, so the read fails rather than send the
// token on. The read runs no git, so a daemon that runs none of its own, as the Kubernetes
// runtime's does not, needs none.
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
		url := origin.URL(repository)
		format, err := advertisedFormat(ctx, client, url, secret)
		if err != nil {
			return nil, fmt.Errorf("read origin's branches and tags of %s: %w", repository, err)
		}
		tips, err := lsRefs(ctx, client, url+"/git-upload-pack", secret, format)
		if err != nil {
			return nil, fmt.Errorf("read origin's branches and tags of %s: %w", repository, err)
		}
		return tips, nil
	}, nil
}

// advertisedFormat reads origin's protocol v2 capability advertisement for the repository at url
// and answers the name of the object format it advertises, or "" where it advertises none, as a
// SHA-1 server may. upload-pack refuses an ls-refs request that names no format of a repository
// stored in any format but SHA-1 ("mismatched object format"), and GitHub then answers 200 with an
// empty body, so the read must know the format before it asks. An advertisement that is not
// version 2, or that names a format commitid does not hold, is an error.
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
		// GitHub opens the advertisement with smart HTTP's service line and its flush
		// (gitprotocol-http); git http-backend leaves both out under version 2.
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

// lsRefsRequest is the body of the ls-refs request: the command, the object format where origin
// advertised one, the delimiter, and the command's arguments, `peel` for an annotated tag's commit
// and the two prefixes of a branch and a tag, then the flush.
func lsRefsRequest(format string) string {
	request := pktLine("command=ls-refs\n")
	if format != "" {
		request += pktLine("object-format=" + format + "\n")
	}
	return request + "0001" + pktLine("peel\n") + pktLine("ref-prefix refs/heads/\n") + pktLine("ref-prefix refs/tags/\n") + "0000"
}

// lsRefs posts the ls-refs request in format to url with token and answers the commit of every ref
// origin lists (lsRefsAnswer).
func lsRefs(ctx context.Context, client *http.Client, url, token, format string) (map[string]bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(lsRefsRequest(format)))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	request.Header.Set("Accept", "application/x-git-upload-pack-result")
	return askOrigin(client, request, token, lsRefsAnswer)
}

// askOrigin makes request of origin in git protocol version 2, with token presented over Basic auth
// as GitHub's x-access-token, and reads its answer with read, bounded at originTipsAnswerBytes. A
// status other than 200 is an error.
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

// lsRefsAnswer reads an ls-refs answer: one pkt-line for each ref, `<id> <name>` and, for an
// annotated tag, ` peeled:<id>`, then a flush. It answers each id of a branch or a tag, the tag's
// own and its commit's. A server may list refs outside the request's prefixes (gitprotocol-v2's
// ref-prefix), so a ref under neither refs/heads/ nor refs/tags/, such as GitHub's
// refs/pull/<n>/head, is passed over. An ERR line, a line that is no ref, and an answer that ends
// before its flush are errors, so a cut connection never passes for an origin with fewer refs. Each
// id is copied out of its line, so the set holds the ids alone.
func lsRefsAnswer(reader *bufio.Reader) (map[string]bool, error) {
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
		if len(fields) < 2 || !commitid.Valid(fields[0]) {
			return nil, fmt.Errorf("origin answered %q, which is not a ref", line)
		}
		if !strings.HasPrefix(fields[1], "refs/heads/") && !strings.HasPrefix(fields[1], "refs/tags/") {
			continue
		}
		tips[strings.Clone(fields[0])] = true
		for _, attribute := range fields[2:] {
			if peeled, ok := strings.CutPrefix(attribute, "peeled:"); ok {
				if !commitid.Valid(peeled) {
					return nil, fmt.Errorf("origin answered %q, whose peeled tag is not an object id", line)
				}
				tips[strings.Clone(peeled)] = true
			}
		}
	}
}

// readPktLine reads one pkt-line: four hexadecimal digits of length, which counts themselves, then
// the payload. It answers the payload, or flush for 0000; any other length under 4 (a delimiter or
// a response end) has no place in a capability advertisement or an ls-refs answer and is an error,
// and so is an answer that ends before a line does.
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

// pktLine is payload as one pkt-line: its length with the four digits that hold it, in
// hexadecimal, then payload.
func pktLine(payload string) string {
	return fmt.Sprintf("%04x%s", len(payload)+4, payload)
}
