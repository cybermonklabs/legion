package dispatchsettings

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type poolReply struct {
	Status      int               `json:"status"`
	ContentType string            `json:"contentType"`
	Headers     map[string]string `json:"headers"`
	Body        string            `json:"body"`
}

type poolResult struct {
	Token     string `json:"token"`
	TokenType string `json:"tokenType"`
	Error     string `json:"error"`
}

type poolCase struct {
	Name           string  `json:"name"`
	STS            *string `json:"sts"`
	IAM            *string `json:"iam"`
	Audience       *string `json:"audience"`
	ServiceAccount *string `json:"serviceAccount"`
	TokenAudience  *string `json:"tokenAudience"`
	Subject        *struct {
		Token     *string `json:"token"`
		TokenType *string `json:"tokenType"`
		Error     *string `json:"error"`
	} `json:"subject"`
	STSReply  *poolReply `json:"stsReply"`
	MintReply *poolReply `json:"mintReply"`
	Describe  string     `json:"describe"`
	Want      struct {
		Result   poolResult      `json:"result"`
		Requests []personRequest `json:"requests"`
	} `json:"want"`
}

type stubSubject struct {
	token subjectToken
	err   error
}

func (s stubSubject) read(context.Context) (subjectToken, error) { return s.token, s.err }

func (s stubSubject) describe() string { return "the subject" }

func TestPoolIdentityMatchesBun(t *testing.T) {
	raw, err := os.ReadFile("testdata/pool_identity_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []poolCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	dead := deadOrigin(t)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var mu sync.Mutex
			requests := []personRequest{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				seen := map[string]string{}
				for _, name := range []string{"Content-Type", "Authorization"} {
					if values := r.Header.Values(name); len(values) > 0 {
						seen[strings.ToLower(name)] = strings.Join(values, ", ")
					}
				}
				mu.Lock()
				requests = append(requests, personRequest{Method: r.Method, Path: r.RequestURI, Headers: seen, Body: string(body)})
				mu.Unlock()
				reply := c.MintReply
				if r.URL.Path == "/v1/token" {
					reply = c.STSReply
				}
				if reply == nil {
					w.WriteHeader(599)
					_, _ = io.WriteString(w, "none")
					return
				}
				for name, value := range reply.Headers {
					w.Header().Set(name, value)
				}
				contentType := reply.ContentType
				if contentType == "" {
					contentType = "application/json"
				}
				w.Header().Set("Content-Type", contentType)
				status := reply.Status
				if status == 0 {
					status = http.StatusOK
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, reply.Body)
			}))
			defer server.Close()
			vars := map[string]string{"ORIGIN": server.URL, "DEAD": dead, "HOSTPORT": strings.TrimPrefix(server.URL, "http://")}
			subject := stubSubject{token: subjectToken{token: "subject-token-1", tokenType: subjectTokenTypeKubernetes}}
			if c.Subject != nil {
				subject.token.token = orString(c.Subject.Token, subject.token.token)
				subject.token.tokenType = orString(c.Subject.TokenType, subject.token.tokenType)
				if c.Subject.Error != nil {
					subject.err = errors.New(*c.Subject.Error)
				}
			}
			source := poolIdentityAt(subject,
				orString(c.Audience, "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/k"),
				orString(c.ServiceAccount, "svc@proj.iam.gserviceaccount.com"),
				orString(c.TokenAudience, "https://broker.example"),
				personFill(orString(c.STS, "${ORIGIN}/v1/token"), vars, 0),
				personFill(orString(c.IAM, "${ORIGIN}"), vars, 0),
				nil)
			var got poolResult
			token, err := source.read(context.Background())
			if err != nil {
				got.Error = err.Error()
			} else {
				got = poolResult{Token: token.token, TokenType: token.tokenType}
			}
			want := c.Want.Result
			want.Error = personFill(want.Error, vars, 0)
			if got != want {
				t.Errorf("result:\n got %+v\nwant %+v", got, want)
			}
			if describe := source.describe(); describe != c.Describe {
				t.Errorf("describe: %q, want %q", describe, c.Describe)
			}
			wantRequests := make([]personRequest, len(c.Want.Requests))
			for i, request := range c.Want.Requests {
				request.Path = personFill(request.Path, vars, 0)
				request.Body = personFill(request.Body, vars, 0)
				wantRequests[i] = request
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(requests, wantRequests) {
				t.Errorf("requests:\n got %+v\nwant %+v", requests, wantRequests)
			}
		})
	}
}
