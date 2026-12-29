package projectaccess_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

func listKeys(t *testing.T) (accesswire.Signer, accesswire.Keys, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := accesswire.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := accesswire.NewKeys(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	body, err := accesswire.Encode(accesswire.List{Projects: []accesswire.Project{{Key: "PP", State: accesswire.Public}}})
	if err != nil {
		t.Fatal(err)
	}
	return signer, keys, body
}

type listAccount struct{ reads atomic.Int32 }

func (a *listAccount) Read() (string, error) { return fmt.Sprintf("account-%d", a.reads.Add(1)), nil }

type listTransport struct {
	base  http.RoundTripper
	calls atomic.Int32
}

func (r *listTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls.Add(1)
	return r.base.RoundTrip(req)
}

func TestAccessListPostsTheQuestionWithTheExistingIdentityAndClient(t *testing.T) {
	t.Parallel()
	signer, keys, body := listKeys(t)
	held, err := signer.Record(10, body)
	if err != nil {
		t.Fatal(err)
	}
	question := accesswire.NewQuestion(held)
	var calls atomic.Int32
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/api/v2/access/list" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json" || r.Header.Get("User-Agent") != "envoy-broker-project-access/test-build" || r.Header.Get("Authorization") != fmt.Sprintf("Bearer account-%d", call) {
			t.Errorf("list-request: got %s %s headers %v", r.Method, r.URL.RequestURI(), r.Header)
		}
		var got accesswire.Question
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !reflect.DeepEqual(got, question) {
			t.Errorf("list-question: got %+v, %v; want %+v", got, err, question)
		}
		answer, err := signer.Answer(got, 11, body, accesswire.MaxWait)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(dispatch.Close)
	transport := &listTransport{base: dispatch.Client().Transport}
	account := &listAccount{}
	client := projectaccess.New(dispatch.URL+"/", account, &http.Client{Transport: transport})
	client.Commit = "test-build"
	for range 2 {
		answer, err := client.AccessList(t.Context(), question)
		if err != nil {
			t.Fatal(err)
		}
		verdict, err := keys.Judge(question, answer, held)
		if err != nil || verdict.Outcome != accesswire.Renumbered || verdict.Record.Number() != 11 {
			t.Fatalf("signed-answer: got %+v, %v; want the real signed renumbering", verdict, err)
		}
	}
	if calls.Load() != 2 || transport.calls.Load() != 2 || account.reads.Load() != 2 {
		t.Fatalf("list-no-cache: server %d, transport %d, account %d; want two each", calls.Load(), transport.calls.Load(), account.reads.Load())
	}
}

func TestAccessListDistinguishesLockedUnavailableUnansweredAndMalformed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"locked", 503, `{"code":"ACCESS_LIST_LOCKED"}`, projectaccess.ErrListLocked},
		{"unavailable", 503, `{"code":"DATABASE_UNAVAILABLE"}`, projectaccess.ErrListUnavailable},
		{"other-unavailable", 503, `not JSON`, projectaccess.ErrListUnavailable},
		{"malformed", 200, `{"signed":`, projectaccess.ErrListMalformed},
		{"empty", 200, ``, projectaccess.ErrListMalformed},
		{"missing-signed", 200, `{}`, projectaccess.ErrListMalformed},
		{"refused", 403, `{"code":"ACCESS_ACCOUNT_REQUIRED"}`, dispatchread.ErrBrokerRefused},
		{"internal", 500, `{"code":"INTERNAL"}`, projectaccess.ErrListUnavailable},
		{"no-route", 404, `{"code":"NOT_FOUND"}`, projectaccess.ErrListRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, row.body)
			}))
			t.Cleanup(dispatch.Close)
			client := projectaccess.New(dispatch.URL, projectaccesstest.StaticAccount("fixture"), dispatch.Client())
			_, err := client.AccessList(t.Context(), accesswire.NewQuestion(accesswire.Record{}))
			if !errors.Is(err, row.want) {
				t.Fatalf("list-failure-%s: got %v, want %v", row.name, err, row.want)
			}
			for _, other := range []error{projectaccess.ErrListLocked, projectaccess.ErrListUnavailable, projectaccess.ErrListMalformed, projectaccess.ErrListRefused, dispatchread.ErrNoAnswer, dispatchread.ErrBrokerRefused} {
				if other != row.want && errors.Is(err, other) {
					t.Errorf("list-failure-%s: also counted as %v", row.name, other)
				}
			}
		})
	}
	t.Run("unanswered", func(t *testing.T) {
		dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		}))
		t.Cleanup(dispatch.Close)
		client := projectaccess.New(dispatch.URL, projectaccesstest.StaticAccount("fixture"), dispatch.Client())
		if _, err := client.AccessList(t.Context(), accesswire.NewQuestion(accesswire.Record{})); !errors.Is(err, dispatchread.ErrNoAnswer) {
			t.Fatalf("list-failure-unanswered: got %v, want ErrNoAnswer", err)
		}
	})
}

func TestAccessListBoundsTheBase64AnswerBeforeReadingIt(t *testing.T) {
	t.Parallel()
	packed := bytes.Repeat([]byte{'x'}, accesswire.MaxPackedListBytes)
	maxBody, err := json.Marshal(accesswire.Answer{Signed: "signed-envelope", List: packed})
	if err != nil {
		t.Fatal(err)
	}
	tooLong := int64(base64.StdEncoding.EncodedLen(accesswire.MaxPackedListBytes) + (64 << 10) + 1)
	for _, row := range []struct {
		name     string
		length   int64
		body     io.Reader
		wantLong bool
	}{
		{"packed-maximum", int64(len(maxBody)), bytes.NewReader(maxBody), false},
		{"body-limit", tooLong, io.MultiReader(strings.NewReader(`{"signed":"`), io.LimitReader(zeroLetters{}, tooLong)), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var read atomic.Int64
			transport := &listBodyTransport{body: row.body, length: row.length, read: &read}
			client := projectaccess.New("http://dispatch.example", projectaccesstest.StaticAccount("fixture"), &http.Client{Transport: transport})
			answer, err := client.AccessList(t.Context(), accesswire.NewQuestion(accesswire.Record{}))
			if row.wantLong {
				if !errors.Is(err, projectaccess.ErrListMalformed) || read.Load() > tooLong {
					t.Fatalf("bounded-list-body: read %d bytes, error %v; want malformed with at most %d read", read.Load(), err, tooLong)
				}
			} else if err != nil || !bytes.Equal(answer.List, packed) {
				t.Fatalf("packed-list-maximum: got %d bytes, %v; want %d", len(answer.List), err, len(packed))
			}
		})
	}
}

type zeroLetters struct{}

func (zeroLetters) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

type listCountedBody struct {
	io.Reader
	read *atomic.Int64
}

func (b listCountedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.read.Add(int64(n))
	return n, err
}
func (listCountedBody) Close() error { return nil }

type listBodyTransport struct {
	body   io.Reader
	length int64
	read   *atomic.Int64
}

func (r *listBodyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: r.length, Body: listCountedBody{r.body, r.read}}, nil
}
