package ciphertoken_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

const heldTokenSetting = "TEST_ACCOUNT_TOKEN_FILE"

func tokenUntil(name string, expires time.Time) string {
	part := base64.RawURLEncoding.EncodeToString
	return part([]byte(`{"alg":"none"}`)) + "." + part(fmt.Appendf(nil, `{"sub":%q,"exp":%d}`, name, expires.Unix())) + ".c2ln"
}

type heldTokenReader interface {
	Read() (string, error)
	Forget()
}

func TestBothAccountReadersHoldATokenByOneRule(t *testing.T) {
	t.Parallel()
	readers := []struct {
		name, named string
		open        func(t *testing.T) (reader heldTokenReader, serve func(token string))
	}{
		{"AccountToken", heldTokenSetting, func(t *testing.T) (heldTokenReader, func(string)) {
			path := filepath.Join(t.TempDir(), "account-token")
			return ciphertoken.NewAccountToken(heldTokenSetting, path), func(token string) {
				if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"GoogleAccount", gatewayAudience, func(*testing.T) (heldTokenReader, func(string)) {
			var source string
			account := mintingAccountOn(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"token":"` + source + `"}`)), Request: r}, nil
			}))
			return account, func(token string) { source = token }
		}},
	}
	for _, reader := range readers {
		for _, row := range []struct {
			name   string
			life   time.Duration
			wait   time.Duration
			forget bool
			again  bool
		}{
			{name: "just inside 30 s it is held", life: time.Hour, wait: 30*time.Second - time.Nanosecond},
			{name: "at 30 s it is read again", life: time.Hour, wait: 30 * time.Second, again: true},
			{name: "11 s before its expiry it is held", life: 21 * time.Second, wait: 10 * time.Second},
			{name: "10 s before its expiry it is read again", life: 21 * time.Second, wait: 11 * time.Second, again: true},
			{name: "after Forget it is read again", life: time.Hour, forget: true, again: true},
			{name: "with no readable expiry it is presented and held", wait: 30*time.Second - time.Nanosecond},
			{name: "with no readable expiry it is read again at 30 s", wait: 30 * time.Second, again: true},
		} {
			t.Run(reader.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					account, serve := reader.open(t)
					first, second := "opaque-first", tokenUntil("second", time.Now().Add(time.Hour))
					if row.life != 0 {
						first = tokenUntil("first", time.Now().Add(row.life))
					}
					serve(first)
					if got, err := account.Read(); err != nil || got != first {
						t.Fatalf("the first read = %q, %v; want %q", got, err, first)
					}
					serve(second)
					time.Sleep(row.wait)
					if row.forget {
						account.Forget()
					}
					want := first
					if row.again {
						want = second
					}
					if got, err := account.Read(); err != nil || got != want {
						t.Errorf("the read %s after the first = %q, %v; want %q", row.wait, got, err, want)
					}
				})
			})
		}

		t.Run(reader.name+"/10 s before its expiry a token is refused, and the next one is read at once", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				account, serve := reader.open(t)
				expires := time.Now().Add(10 * time.Second)
				near := tokenUntil("near", expires)
				serve(near)
				got, err := account.Read()
				if got != "" || err == nil || !strings.Contains(err.Error(), reader.named) || !strings.Contains(err.Error(), expires.UTC().Format(time.RFC3339)) {
					t.Fatalf("Read = %q, %v; want no token and an error naming %s and the expiry", got, err, reader.named)
				}
				if strings.Contains(err.Error(), near) {
					t.Errorf("the error %q prints the token", err)
				}
				next := tokenUntil("next", time.Now().Add(time.Hour))
				serve(next)
				if got, err := account.Read(); err != nil || got != next {
					t.Errorf("the read after the refusal = %q, %v; want %q", got, err, next)
				}
			})
		})

		t.Run(reader.name+"/an empty token is refused", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				account, serve := reader.open(t)
				serve("")
				if got, err := account.Read(); got != "" || err == nil || !strings.Contains(err.Error(), reader.named) {
					t.Errorf("Read = %q, %v; want no token and an error naming %s", got, err, reader.named)
				}
			})
		})
	}
}

func TestACallerWhoseContextEndsLeavesTheMintToTheOthers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		mints := 0
		account := mintingAccountOn(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			mints++
			<-release
			return mintedGoogleToken(r), nil
		}))
		type answer struct {
			token string
			err   error
		}
		read := func(ctx context.Context) <-chan answer {
			answered := make(chan answer, 1)
			go func() {
				token, err := account.ReadContext(ctx)
				answered <- answer{token, err}
			}()
			synctest.Wait()
			return answered
		}
		ctx, leave := context.WithCancel(t.Context())
		leaving, staying := read(ctx), read(t.Context())

		leave()
		if got := <-leaving; got.token != "" || !errors.Is(got.err, context.Canceled) {
			t.Errorf("the caller whose context ended = %q, %v; want no token and its context's end", got.token, got.err)
		}
		close(release)
		if got := <-staying; got.err != nil || got.token != ciphertokentest.IAMIdentityToken {
			t.Errorf("the caller that stayed = %q, %v; want the minted token", got.token, got.err)
		}
		if got, err := ciphertoken.RenewForTest(account); err != nil || got != ciphertokentest.IAMIdentityToken {
			t.Errorf("a flight that begins with a token held = %q, %v; want the held token", got, err)
		}
		if mints != 1 {
			t.Errorf("the token was minted %d times, want once", mints)
		}
	})
}
