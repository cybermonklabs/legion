package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// sideServers is one side of the run as the run reaches it: each world's servers and the clone
// each serves, the control server of the process that serves them, and the id this side's server
// made in place of each the recorder's made.
type sideServers struct {
	which   side
	worlds  map[string]map[string]string
	control string
	pools   map[string]*pgxpool.Pool
	logged  map[string]*sidebyside.ChangeCursor
	ids     map[string]string
	// serials maps, for each sequence (by the domain tableShape.Serial names), each number a
	// replayed row carried on the recorder to the number this side gave that row.
	serials map[string]map[string]string
}

// runner sends each request to both sides, one side and then the other, and compares what each
// answered, stored and published.
type runner struct {
	cmp      *comparer
	client   *http.Client
	sides    [2]*sideServers
	shapes   map[string]map[string]tableShape
	keys     map[string]*ecdsa.PrivateKey
	origins  map[string]string
	log      *runLog
	progress io.Writer
	// private is each side's path from each table to projects (privatePaths), by which a row a
	// Setup wrote is found in a private project.
	private [2]map[string][]privateStep
}

// requestBound is the longest the run waits for one answer: a drive's request answers in the
// recorder's own process, so one that has not answered by then hangs.
const requestBound = 2 * time.Minute

// settleRounds bounds the settles after one request: work a settle finishes can start more, such as
// a document's settlement appending events that other work follows, so the run settles again while
// a round finds new changes.
const settleRounds = 8

func newClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 4},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: requestBound,
	}
}

func (r *runner) sendAll(ctx context.Context, requests []sidebyside.Request, first int) error {
	beaten := time.Now()
	for k, request := range requests {
		at := first + k
		var answers [2]answer
		var changes [2][]change
		var published [2]sidebyside.Published
		for _, which := range []side{base, head} {
			s := r.sides[which]
			if s.ids == nil {
				s.ids = map[string]string{}
			}
			start := time.Now()
			if request.Replay != nil {
				if err := s.replay(ctx, request.World, request.Replay, r.shapes[request.World]); err != nil {
					return fmt.Errorf("request %d (the store writes of the Setup of %s) on the %s: %w", at, request.Mount, which, err)
				}
			} else {
				sent := s.rewrite(request)
				proof, err := r.prove(sent)
				if err != nil {
					return fmt.Errorf("request %d: %w", at, err)
				}
				start = time.Now()
				if answers[which], err = s.send(ctx, r.client, sent, proof); err != nil {
					return fmt.Errorf("request %d (%s as %s) to the %s: %w", at, request.Mount, request.Caller, which, err)
				}
				s.learn(request.Answer, answers[which])
			}
			changed, err := s.changes(ctx, request.World)
			if err != nil {
				return fmt.Errorf("request %d on the %s: %w", at, which, err)
			}
			if request.Writes || request.Replay != nil || len(changed) > 0 {
				for round := 1; ; round++ {
					if err := s.settle(ctx, r.client, request.World); err != nil {
						return fmt.Errorf("request %d on the %s: %w", at, which, err)
					}
					later, err := s.changes(ctx, request.World)
					if err != nil {
						return fmt.Errorf("request %d on the %s: %w", at, which, err)
					}
					changed = append(changed, later...)
					if len(later) == 0 || round == settleRounds {
						break
					}
				}
			}
			r.cmp.window(which, at, start, time.Now())
			changes[which] = changed
			if request.Setup > 0 || request.Replay != nil {
				if err := r.notePrivate(ctx, which, s.pools[request.World], changed); err != nil {
					return fmt.Errorf("request %d on the %s: %w", at, which, err)
				}
			}
			if published[which], err = s.published(ctx, r.client, request.World); err != nil {
				return fmt.Errorf("request %d on the %s: %w", at, which, err)
			}
			owed, err := stillOwed(ctx, s.pools[request.World], changed)
			if err != nil {
				return fmt.Errorf("request %d on the %s: %w", at, which, err)
			}
			for _, table := range owed {
				if r.log.Owed[request.Mount] == nil {
					r.log.Owed[request.Mount] = map[string]bool{}
				}
				r.log.Owed[request.Mount][table] = true
			}
		}
		for _, written := range append(changes[base], changes[head]...) {
			r.log.Changed[written.Table] = true
		}
		found := r.cmp.rows(at, r.shapes[request.World], changes[base], changes[head])
		found = append(found, r.cmp.published(at, published[base], published[head])...)
		if request.Replay == nil {
			found = append(r.cmp.answers(at, answers[base], answers[head]), found...)
			if request.Answer != nil && answers[base].Status != request.Answer.Status {
				r.log.ServedOtherwise = append(r.log.ServedOtherwise, servedOtherwise{Request: at, Route: request.Mount, Caller: request.Caller,
					Recorded: request.Answer.Status, Served: answers[base].Status})
			}
		}
		r.log.Differences = append(r.log.Differences, found...)
		if r.progress != nil && ((k+1)%500 == 0 || time.Since(beaten) >= beat) {
			say(r.progress, "sending: %d of %d requests sent to both sides, the last %s in %s; %d differences", k+1, len(requests),
				request.Mount, request.World, len(r.log.Differences))
			beaten = time.Now()
		}
	}
	return nil
}

// prove signs a broker token's DPoP proof for the request as one side sends it, with the key the
// recorder bound the token to.
func (r *runner) prove(request sidebyside.Request) (string, error) {
	if request.DPoPKey == "" {
		return "", nil
	}
	key := r.keys[request.DPoPKey]
	if key == nil {
		return "", fmt.Errorf("the recording holds no DPoP key %q", request.DPoPKey)
	}
	return signProof(key, request.Method, r.origins[request.World]+request.Target, request.Header.Get("Authorization"))
}

type capturedSigning struct{ signed *http.Request }

func (c *capturedSigning) RoundTrip(request *http.Request) (*http.Response, error) {
	c.signed = request
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: request}, nil
}

func signProof(key *ecdsa.PrivateKey, method, target, authorization string) (string, error) {
	capture := &capturedSigning{}
	signing, err := http.NewRequest(method, target, nil)
	if err != nil {
		return "", fmt.Errorf("build the request to sign: %w", err)
	}
	signing.Header.Set("Authorization", authorization)
	response, err := cipherclient.NewDPoPTransport(key, capture).RoundTrip(signing)
	if err != nil {
		return "", fmt.Errorf("sign the request's DPoP proof: %w", err)
	}
	response.Body.Close()
	return capture.signed.Header.Get("DPoP"), nil
}

func parseKey(text string) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("the DPoP key holds no PEM block")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("read the DPoP key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("the DPoP key is a %T, not an ECDSA key", parsed)
	}
	return key, nil
}

var socketHeaders = []string{"Upgrade", "Connection", "Sec-Websocket-Key", "Sec-Websocket-Version", "Sec-Websocket-Extensions", "Sec-Websocket-Protocol"}

func (s *sideServers) send(ctx context.Context, client *http.Client, request sidebyside.Request, proof string) (answer, error) {
	address, ok := s.worlds[request.World][request.Server]
	if !ok {
		return answer{}, fmt.Errorf("the %s serves no %q server of the world %q", s.which, request.Server, request.World)
	}
	header := request.Header.Clone()
	if header == nil {
		header = http.Header{}
	}
	if proof != "" {
		header.Set("DPoP", proof)
	}
	if request.Socket {
		return dialSocket(ctx, address, request, header)
	}
	sending, err := http.NewRequestWithContext(ctx, request.Method, address+request.Target, bytes.NewReader(request.Body))
	if err != nil {
		return answer{}, fmt.Errorf("build the request: %w", err)
	}
	sending.Header = header
	if request.Host != "" {
		sending.Host = request.Host
	}
	response, err := client.Do(sending)
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return answer{Status: -1, Body: []byte(fmt.Sprintf("no answer within %s", requestBound))}, nil
	}
	if err != nil {
		return answer{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return answer{}, fmt.Errorf("read the answer: %w", err)
	}
	return answer{Status: response.StatusCode, Header: response.Header, Body: body}, nil
}

func dialSocket(ctx context.Context, address string, request sidebyside.Request, header http.Header) (answer, error) {
	for _, name := range socketHeaders {
		header.Del(name)
	}
	if request.Host != "" {
		header.Set("Host", request.Host)
	}
	bounded, cancel := context.WithTimeout(ctx, requestBound)
	defer cancel()
	conn, response, err := gws.DefaultDialer.DialContext(bounded, "ws"+strings.TrimPrefix(address, "http")+request.Target, header)
	if conn != nil {
		_ = conn.Close()
	}
	if response == nil {
		return answer{}, fmt.Errorf("the upgrade got no answer: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return answer{}, fmt.Errorf("read the upgrade's answer: %w", err)
	}
	return answer{Status: response.StatusCode, Header: response.Header, Body: body}, nil
}

func (s *sideServers) changes(ctx context.Context, world string) ([]change, error) {
	cursor := s.logged[world]
	if cursor == nil {
		cursor = &sidebyside.ChangeCursor{}
		s.logged[world] = cursor
	}
	return readChanges(ctx, s.pools[world], cursor)
}

func (s *sideServers) settle(ctx context.Context, client *http.Client, world string) error {
	_, err := s.call(ctx, client, http.MethodPost, "/settle", world)
	if err != nil {
		return fmt.Errorf("settle the world %q: %w", world, err)
	}
	return nil
}

func (s *sideServers) published(ctx context.Context, client *http.Client, world string) (sidebyside.Published, error) {
	body, err := s.call(ctx, client, http.MethodGet, "/published", world)
	if err != nil {
		return sidebyside.Published{}, fmt.Errorf("read what the world %q published: %w", world, err)
	}
	var published sidebyside.Published
	if err := json.Unmarshal(body, &published); err != nil {
		return sidebyside.Published{}, fmt.Errorf("decode what the world %q published: %w", world, err)
	}
	return published, nil
}

// settleBound is the longest a settle may take: the serve mode's waits end at its test binary's
// deadline, far later.
const settleBound = 5 * time.Minute

func (s *sideServers) call(ctx context.Context, client *http.Client, method, path, world string) ([]byte, error) {
	bounded, cancel := context.WithTimeout(ctx, settleBound)
	defer cancel()
	calling, err := http.NewRequestWithContext(bounded, method, s.control+path+"?world="+url.QueryEscape(world), nil)
	if err != nil {
		return nil, err
	}
	unbounded := *client
	unbounded.Timeout = 0
	response, err := unbounded.Do(calling)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the control server answered %d: %s", response.StatusCode, body)
	}
	return body, nil
}
