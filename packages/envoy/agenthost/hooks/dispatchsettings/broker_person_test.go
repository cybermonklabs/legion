package dispatchsettings

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type personReply struct {
	Status      int               `json:"status"`
	ContentType *string           `json:"contentType"`
	Headers     map[string]string `json:"headers"`
	Body        string            `json:"body"`
}

type personRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type personResult struct {
	Token     string `json:"token"`
	TokenType string `json:"tokenType"`
	Error     string `json:"error"`
	Class     string `json:"class"`
	Thrown    string `json:"thrown"`
}

type personCase struct {
	Name         string  `json:"name"`
	Issuer       *string `json:"issuer"`
	ClientID     *string `json:"clientId"`
	ClientSecret *string `json:"clientSecret"`
	Record       *struct {
		Person       *string `json:"person"`
		RefreshToken *string `json:"refresh_token"`
		ClientID     *string `json:"client_id"`
	} `json:"record"`
	Discovery *personReply `json:"discovery"`
	Token     *personReply `json:"token"`
	IDToken   *struct {
		Header       string `json:"header"`
		Claims       string `json:"claims"`
		HeaderSuffix string `json:"headerSuffix"`
	} `json:"idToken"`
	IDTokenRaw *string `json:"idTokenRaw"`
	Reads      int     `json:"reads"`
	Describe   string  `json:"describe"`
	Want       struct {
		Results  []personResult  `json:"results"`
		Requests []personRequest `json:"requests"`
	} `json:"want"`
}

var personNow = regexp.MustCompile(`\$\{NOW([+-]\d+)?\}`)

func personFill(text string, vars map[string]string, now int64) string {
	text = personNow.ReplaceAllStringFunc(text, func(match string) string {
		offset := int64(0)
		if parts := personNow.FindStringSubmatch(match); parts[1] != "" {
			offset, _ = strconv.ParseInt(parts[1], 10, 64)
		}
		return strconv.FormatInt(now+offset, 10)
	})
	for name, value := range vars {
		text = strings.ReplaceAll(text, "${"+name+"}", value)
	}
	return text
}

func orString(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

func deadOrigin(t *testing.T) string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + listener.Addr().String()
	_ = listener.Close()
	return origin
}

func TestPersonIdentityMatchesBun(t *testing.T) {
	raw, err := os.ReadFile("testdata/person_identity_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []personCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	dead := deadOrigin(t)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var mu sync.Mutex
			requests := []personRequest{}
			replies := map[string]*personReply{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				seen := map[string]string{}
				for _, name := range []string{"User-Agent", "Accept", "Content-Type", "Authorization", "DPoP"} {
					if values := r.Header.Values(name); len(values) > 0 {
						seen[strings.ToLower(name)] = strings.Join(values, ", ")
					}
				}
				mu.Lock()
				requests = append(requests, personRequest{Method: r.Method, Path: r.URL.RequestURI(), Headers: seen, Body: string(body)})
				reply := replies[r.Method]
				mu.Unlock()
				if reply == nil {
					w.WriteHeader(599)
					_, _ = io.WriteString(w, "none")
					return
				}
				for name, value := range reply.Headers {
					w.Header().Set(name, value)
				}
				w.Header().Set("Content-Type", orString(reply.ContentType, "application/json"))
				status := reply.Status
				if status == 0 {
					status = http.StatusOK
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, reply.Body)
			}))
			defer server.Close()
			origin := server.URL
			now := time.Now().Unix()
			vars := map[string]string{"ORIGIN": origin, "DEAD": dead, "HOSTPORT": strings.TrimPrefix(origin, "http://")}
			idToken := ""
			switch {
			case c.IDToken != nil:
				encode := base64.RawURLEncoding.EncodeToString
				idToken = encode([]byte(personFill(c.IDToken.Header, vars, now))) + c.IDToken.HeaderSuffix + "." + encode([]byte(personFill(c.IDToken.Claims, vars, now))) + ".c2ln"
			case c.IDTokenRaw != nil:
				idToken = *c.IDTokenRaw
			}
			vars["ID_TOKEN"] = idToken
			made := func(reply *personReply) *personReply {
				if reply == nil {
					return nil
				}
				copied := *reply
				if copied.Body == "BASE" {
					copied.Body = `{"issuer":"` + origin + `/issuer","token_endpoint":"` + origin + `/token"}`
				} else {
					copied.Body = personFill(copied.Body, vars, now)
				}
				return &copied
			}
			mu.Lock()
			replies[http.MethodGet], replies[http.MethodPost] = made(c.Discovery), made(c.Token)
			mu.Unlock()
			record := &signInRecord{person: "alice@example.com", refreshToken: "refresh-1"}
			if c.Record != nil {
				record.person = orString(c.Record.Person, record.person)
				record.refreshToken = orString(c.Record.RefreshToken, record.refreshToken)
				record.clientID = orString(c.Record.ClientID, "")
			}
			flow := &signInFlow{
				issuer:       personFill(orString(c.Issuer, "${ORIGIN}/issuer"), vars, now),
				clientID:     orString(c.ClientID, "client-1"),
				clientSecret: orString(c.ClientSecret, "secret-1"),
			}
			got := []personResult{}
			describe := ""
			source, err := personIdentity(record, flow, nil)
			if err != nil {
				got = append(got, personResult{Thrown: err.Error()})
			} else {
				describe = source.describe()
				reads := c.Reads
				if reads == 0 {
					reads = 1
				}
				for range reads {
					token, err := source.read(context.Background())
					if err != nil {
						class := "Error"
						var ended *signInEndedError
						if errors.As(err, &ended) {
							class = "SignInEndedError"
						}
						got = append(got, personResult{Error: err.Error(), Class: class})
						continue
					}
					got = append(got, personResult{Token: token.token, TokenType: token.tokenType})
				}
			}
			want := make([]personResult, len(c.Want.Results))
			for i, result := range c.Want.Results {
				result.Token = personFill(result.Token, vars, now)
				result.Error = personFill(result.Error, vars, now)
				result.Thrown = personFill(result.Thrown, vars, now)
				want[i] = result
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("results:\n got %+v\nwant %+v", got, want)
			}
			if describe != c.Describe {
				t.Errorf("describe: %q, want %q", describe, c.Describe)
			}
			wantRequests := make([]personRequest, len(c.Want.Requests))
			for i, request := range c.Want.Requests {
				request.Path = personFill(request.Path, vars, now)
				request.Body = personFill(request.Body, vars, now)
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
