package dispatchsettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type bunDeviceLoginText struct {
	Files     []testFile      `json:"files"`
	BrokerURL string          `json:"brokerUrl"`
	Answer    json.RawMessage `json:"answer"`
	Message   string          `json:"message"`
}

type bunDeviceLoginCaseFile struct {
	Reads []struct {
		Name  string     `json:"name"`
		Path  string     `json:"path"`
		Files []testFile `json:"files"`
		Want  any        `json:"want"`
	} `json:"reads"`
	Texts       map[string]bunDeviceLoginText `json:"texts"`
	SessionName string                        `json:"sessionName"`
	Thumbprint  string                        `json:"thumbprint"`
}

func bunDeviceLoginCases(t *testing.T) bunDeviceLoginCaseFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "devicelogin_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases bunDeviceLoginCaseFile
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func deviceLoginFields(login *deviceLogin) map[string]any {
	fields := map[string]any{
		"credentialId":      login.credentialID,
		"refreshToken":      login.refreshToken,
		"expiresAt":         isoString(login.expiresAt),
		"broker":            login.broker,
		"accessToken":       login.accessToken,
		"accessExpiresAt":   nil,
		"accessLifeSeconds": nil,
		"dispatchScopes":    nil,
	}
	if login.accessExpiresAt != nil {
		fields["accessExpiresAt"] = isoString(*login.accessExpiresAt)
	}
	if login.accessLifeSeconds != nil {
		fields["accessLifeSeconds"] = *login.accessLifeSeconds
	}
	if login.dispatchScopes != nil {
		fields["dispatchScopes"] = login.dispatchScopes
	}
	return fields
}

func withBroker(files []testFile, broker string) []testFile {
	out := make([]testFile, len(files))
	for i, file := range files {
		out[i] = file
		if file.Text != nil {
			text := strings.ReplaceAll(*file.Text, "${BROKER}", broker)
			out[i].Text = &text
		}
	}
	return out
}

func spendNothing(subjectToken) error { return nil }

func TestReadDeviceLoginMatchesTheBunRecording(t *testing.T) {
	for _, c := range bunDeviceLoginCases(t).Reads {
		t.Run(c.Name, func(t *testing.T) {
			root := testRoot(t)
			writeTestFiles(t, root, c.Files)
			var got any
			login, err := readDeviceLogin(strings.ReplaceAll(c.Path, "${ROOT}", root), nil)
			if err != nil {
				got = map[string]any{"thrown": err.Error()}
			} else {
				got = deviceLoginFields(login)
			}
			if got, want := normalJSON(t, got, root), normalJSON(t, c.Want, root); got != want {
				t.Errorf("readDeviceLogin:\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestDeviceLoginTextsMatchTheBunRecording(t *testing.T) {
	cases := bunDeviceLoginCases(t)
	if got := deviceLoginSessionName("abcdefghijklmnopqrstuvwxyz"); got != cases.SessionName {
		t.Errorf("deviceLoginSessionName = %q, want %q", got, cases.SessionName)
	}
	ended := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json;charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"ended"}`))
	}))
	defer ended.Close()
	for _, name := range []string{"otherBroker", "otherBrokerSignIn", "replaced", "lockLost", "ended", "endedSignIn"} {
		c := cases.Texts[name]
		t.Run(name, func(t *testing.T) {
			root := testRoot(t)
			path := filepath.Join(root, "login", "device-login.json")
			brokerURL := c.BrokerURL
			if brokerURL == "" {
				brokerURL = ended.URL
			}
			files := withBroker(c.Files, ended.URL)
			var err error
			switch name {
			case "replaced":
				writeTestFiles(t, root, files[:2])
				identity := newDeviceLoginIdentity(path, brokerURL, nil)
				if _, err := identity.key(); err != nil {
					t.Fatal(err)
				}
				writeTestFiles(t, root, files[2:])
				err = identity.spend(context.Background(), 0, spendNothing)
			case "lockLost":
				writeTestFiles(t, root, files)
				login, readErr := readDeviceLogin(path, nil)
				if readErr != nil {
					t.Fatal(readErr)
				}
				_, err = refreshDeviceLogin(context.Background(), path, login, "this machine's device login", func() (bool, error) { return false, nil }, nil)
			default:
				writeTestFiles(t, root, files)
				err = newDeviceLoginIdentity(path, brokerURL, nil).spend(context.Background(), 0, spendNothing)
			}
			if err == nil || err.Error() != c.Message {
				t.Errorf("got  %v\nwant %s", err, c.Message)
			}
		})
	}
}

func TestARefreshAnswerTheLoginCannotKeepIsRefusedAndTheFileStays(t *testing.T) {
	cases := bunDeviceLoginCases(t)
	for _, name := range []string{"droppedScopes", "droppedScopesNone", "strippedBad", "noCredential", "badExpiry", "bearer", "controlChar"} {
		c := cases.Texts[name]
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json;charset=utf-8")
				_, _ = w.Write(c.Answer)
			}))
			defer server.Close()
			root := testRoot(t)
			path := filepath.Join(root, "login", "device-login.json")
			writeTestFiles(t, root, withBroker(c.Files, server.URL))
			before := readText(path)
			err := newDeviceLoginIdentity(path, server.URL, nil).spend(context.Background(), 0, spendNothing)
			if want := strings.ReplaceAll(c.Message, "${BROKER}", server.URL); err == nil || err.Error() != want {
				t.Errorf("got  %v\nwant %s", err, want)
			}
			if after := readText(path); after != before {
				t.Errorf("the file changed to %s", after)
			}
		})
	}
}

type fakeLoginBroker struct {
	server    *httptest.Server
	delay     time.Duration
	mu        sync.Mutex
	refreshes int
	refused   int
	current   string
}

func newFakeLoginBroker(t *testing.T, delay time.Duration) *fakeLoginBroker {
	t.Helper()
	broker := &fakeLoginBroker{delay: delay, current: "refresh-0"}
	broker.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.URL.Path != tokenPath || r.Form.Get("grant_type") != deviceLoginRefreshGrant || r.Header.Get("DPoP") == "" {
			http.Error(w, "unexpected request", http.StatusTeapot)
			return
		}
		time.Sleep(broker.delay)
		broker.mu.Lock()
		defer broker.mu.Unlock()
		broker.refreshes++
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("refresh_token") != broker.current {
			broker.refused++
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		n := broker.refreshes
		broker.current = fmt.Sprintf("refresh-%d", n)
		_, _ = fmt.Fprintf(w, `{"access_token":"access-%d","token_type":"DPoP","expires_in":900,"refresh_token":"refresh-%d","credential_id":"cred-device-1","credential_expires_at":"2027-02-01T00:00:00.000Z"}`, n, n)
	}))
	t.Cleanup(broker.server.Close)
	return broker
}

func (b *fakeLoginBroker) counts() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refreshes, b.refused
}

func writeLoginAt(t *testing.T, broker string, accessExpiresAt time.Time) string {
	t.Helper()
	path := lockTestPath(t)
	var login map[string]any
	if err := json.Unmarshal([]byte(lockTestLogin), &login); err != nil {
		t.Fatal(err)
	}
	login["broker"] = broker
	login["refresh_token"] = "refresh-0"
	login["access_token"] = "access-0"
	login["access_expires_at"] = isoString(accessExpiresAt)
	login["access_life_seconds"] = 900
	raw, _ := json.Marshal(login)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const (
	childLoginPath   = "DEVICE_LOGIN_TEST_CHILD_PATH"
	childLoginBroker = "DEVICE_LOGIN_TEST_CHILD_BROKER"
)

func TestTwoProcessesRefreshingAtOnceKeepBothRefreshes(t *testing.T) {
	if path := os.Getenv(childLoginPath); path != "" {
		err := newDeviceLoginIdentity(path, os.Getenv(childLoginBroker), nil).spend(context.Background(), 0, func(subject subjectToken) error {
			fmt.Print(subject.token)
			return nil
		})
		if err != nil {
			fmt.Print("error: " + err.Error())
			os.Exit(1)
		}
		os.Exit(0)
	}
	broker := newFakeLoginBroker(t, 300*time.Millisecond)
	path := writeLoginAt(t, broker.server.URL, time.Now().Add(-time.Minute))
	outputs := make([]string, 3)
	var wg sync.WaitGroup
	for i := range outputs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			child := exec.Command(os.Args[0], "-test.run=^TestTwoProcessesRefreshingAtOnceKeepBothRefreshes$")
			child.Env = append(os.Environ(), childLoginPath+"="+path, childLoginBroker+"="+broker.server.URL)
			out, err := child.Output()
			outputs[i] = string(out)
			if err != nil {
				outputs[i] += " (" + err.Error() + ")"
			}
		}()
	}
	wg.Wait()
	for i, out := range outputs {
		if out != "access-1" {
			t.Errorf("process %d traded %q, want access-1", i, out)
		}
	}
	if refreshes, refused := broker.counts(); refreshes != 1 || refused != 0 {
		t.Errorf("the broker saw %d refreshes, %d refused; want 1, 0", refreshes, refused)
	}
	login, err := readDeviceLogin(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if login.refreshToken != "refresh-1" || login.accessToken != "access-1" {
		t.Errorf("the file keeps refresh %q and access %q, want refresh-1 and access-1", login.refreshToken, login.accessToken)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file is %v (%v), want mode 0600", info.Mode(), err)
	}
	absent(t, path+".lock")
}

func TestTwoSessionsOfOneProcessRefreshingAtOnceMakeOneRefresh(t *testing.T) {
	broker := newFakeLoginBroker(t, 300*time.Millisecond)
	path := writeLoginAt(t, broker.server.URL, time.Now().Add(-time.Minute))
	tokens := make([]string, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = newDeviceLoginIdentity(path, broker.server.URL, nil).spend(context.Background(), 0, func(subject subjectToken) error {
				tokens[i] = subject.token
				return nil
			})
		}()
	}
	wg.Wait()
	for i := range tokens {
		if errs[i] != nil || tokens[i] != "access-1" {
			t.Errorf("session %d traded %q (%v), want access-1", i, tokens[i], errs[i])
		}
	}
	if refreshes, _ := broker.counts(); refreshes != 1 {
		t.Errorf("the broker saw %d refreshes, want 1", refreshes)
	}
	absent(t, path+".lock")
}

func TestAHolderThatLostItsLockWhileItWasStoppedRefreshesNothingAndKeepsNothing(t *testing.T) {
	cases := bunDeviceLoginCases(t)
	broker := newFakeLoginBroker(t, 0)
	path := writeLoginAt(t, broker.server.URL, time.Now().Add(-time.Minute))
	login, err := readDeviceLogin(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, lost := refreshDeviceLogin(context.Background(), path, login, "this machine's device login", func() (bool, error) { return false, nil }, nil)
	if refreshes, _ := broker.counts(); refreshes != 0 {
		t.Errorf("the broker saw %d refreshes, want 0", refreshes)
	}
	if lost == nil || lost.Error() != cases.Texts["lockLost"].Message {
		t.Errorf("got %v", lost)
	}
	reads := 0
	_, lostMeanwhile := refreshDeviceLogin(context.Background(), path, login, "this machine's device login", func() (bool, error) {
		reads++
		return reads == 1, nil
	}, nil)
	if refreshes, _ := broker.counts(); refreshes != 1 {
		t.Errorf("the broker saw %d refreshes, want 1", refreshes)
	}
	if lostMeanwhile == nil || lostMeanwhile.Error() != cases.Texts["lockLost"].Message {
		t.Errorf("got %v", lostMeanwhile)
	}
	if kept, err := readDeviceLogin(path, nil); err != nil || kept.refreshToken != "refresh-0" {
		t.Errorf("the file keeps %v (%v), want refresh-0", kept, err)
	}
}

func TestAKeptAccessTokenTheBrokerRefusesIsRefreshedAtOnceAndTradedAgain(t *testing.T) {
	broker := newFakeLoginBroker(t, 0)
	path := writeLoginAt(t, broker.server.URL, time.Now().Add(time.Hour))
	var traded []string
	err := newDeviceLoginIdentity(path, broker.server.URL, nil).spend(context.Background(), 0, func(subject subjectToken) error {
		traded = append(traded, subject.token)
		if len(traded) == 1 {
			return &brokerRefusedError{message: "not honoured", subjectNotHonoured: true}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(traded, ",") != "access-0,access-1" {
		t.Errorf("traded %q, want access-0 then access-1", traded)
	}
	if refreshes, _ := broker.counts(); refreshes != 1 {
		t.Errorf("the broker saw %d refreshes, want 1", refreshes)
	}
}

func TestATradeRefusedUnderALockStillHeldAfterARefreshJustMadeIsFinal(t *testing.T) {
	broker := newFakeLoginBroker(t, 0)
	path := writeLoginAt(t, broker.server.URL, time.Now().Add(-time.Minute))
	refusal := &brokerRefusedError{message: "not honoured", subjectNotHonoured: true}
	trades := 0
	err := newDeviceLoginIdentity(path, broker.server.URL, nil).spend(context.Background(), 0, func(subjectToken) error {
		trades++
		return refusal
	})
	if !errors.Is(err, refusal) || trades != 1 {
		t.Errorf("got %v after %d trades, want the refusal after 1", err, trades)
	}
	if refreshes, _ := broker.counts(); refreshes != 1 {
		t.Errorf("the broker saw %d refreshes, want 1", refreshes)
	}
}

func TestAReadTradeRefreshesAnAccessTokenThatLivesLessThanHalfItsLife(t *testing.T) {
	broker := newFakeLoginBroker(t, 0)
	path := writeLoginAt(t, broker.server.URL, time.Now().Add(5*time.Minute))
	identity := newDeviceLoginIdentity(path, broker.server.URL, nil)
	var traded string
	if err := identity.spend(context.Background(), 0, func(subject subjectToken) error {
		traded = subject.token
		return nil
	}); err != nil || traded != "access-0" {
		t.Fatalf("a trade with no least life traded %q (%v), want access-0", traded, err)
	}
	if err := identity.spend(context.Background(), 301*time.Second, func(subject subjectToken) error {
		traded = subject.token
		return nil
	}); err != nil || traded != "access-1" {
		t.Fatalf("a read trade traded %q (%v), want access-1", traded, err)
	}
	if thumbprint, err := identity.thumbprint(); err != nil || thumbprint != bunDeviceLoginCases(t).Thumbprint {
		t.Errorf("thumbprint %q (%v), want %q", thumbprint, err, bunDeviceLoginCases(t).Thumbprint)
	}
}
