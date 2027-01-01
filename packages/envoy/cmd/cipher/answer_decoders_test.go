package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
)

func TestTheAnswerDecodersPrintTheAnswerOnlyAsTheAddressLetsItPrint(t *testing.T) {
	t.Parallel()
	password := "hunter2pw-" + "decoders-5e1b"
	echo := `"` + password + `"`
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	signer := &fileSigner{key: key, enrollmentID: "enr-test"}
	ctx := context.Background()
	decoders := []struct {
		call string
		body string
		run  func(c *client) error
	}{
		{"decode create request response", `4815162342`, func(c *client) error {
			_, _, err := c.CreateRequest(ctx, signer, []string{"SCRATCH_TEST"}, "", nil, "", nil)
			return err
		}},
		{"decode request status", `{"state":"granted","decided_at":` + echo + `}`, func(c *client) error {
			_, _, err := c.GetRequest(ctx, signer, "req-1", 0)
			return err
		}},
		{"decode grant values", `{"values":{},"expires_at":` + echo + `}`, func(c *client) error {
			_, err := c.GrantValues(ctx, signer, "grant-1", releaseCall{})
			return err
		}},
		{"decode self", `{"enrollment_id":"enr-test","lease_expires_at":` + echo + `}`, func(c *client) error {
			_, _, err := c.Self(ctx, signer)
			return err
		}},
		{"decode renew response", `{"lease_expires_at":` + echo + `}`, func(c *client) error {
			_, err := c.RenewEnrollment(ctx, signer, "enr-test", "")
			return err
		}},
		{"decode settings", `4815162342`, func(c *client) error {
			_, err := c.Settings(ctx)
			return err
		}},
		{"decode reread", `4815162342`, func(c *client) error {
			_, err := c.RereadSecret(ctx, signer, "SCRATCH_TEST", false)
			return err
		}},
		{"decode machine logins", `{"credentials":[{"credential_id":"lcred-1","issued_at":` + echo + `}]}`, func(c *client) error {
			_, _, err := c.OperatorMachines(ctx, signer)
			return err
		}},
		{"decode grants", `{"grants":[{"grant_id":"grant-1","created_at":` + echo + `}]}`, func(c *client) error {
			_, _, err := c.OperatorGrants(ctx, signer)
			return err
		}},
	}
	for _, decoder := range decoders {
		answer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(decoder.body))
		}))
		t.Cleanup(answer.Close)
		echoes := strings.Contains(decoder.body, password)
		t.Run(decoder.call+", beside a credentialed address", func(t *testing.T) {
			credentialed, err := url.Parse(answer.URL)
			if err != nil {
				t.Fatal(err)
			}
			credentialed.User = url.UserPassword("demouser7q", password)
			err = decoder.run(newClient(cipheraddr.New(credentialed.String())))
			if err == nil {
				t.Fatal("the answer was read")
			}
			wantNamedNotPrinted(t, "the error", err.Error(), []string{decoder.call + ": " + cipheraddr.WordsNotPrinted}, password, "demouser7q")
		})
		t.Run("control: "+decoder.call+", beside a clean address", func(t *testing.T) {
			err := decoder.run(newClient(cipheraddr.New(answer.URL)))
			if err == nil || !strings.Contains(err.Error(), decoder.call+": ") || strings.Contains(err.Error(), cipheraddr.WordsNotPrinted) {
				t.Fatalf("the error %v does not print the decoder's words beside a clean address", err)
			}
			if echoes && !strings.Contains(err.Error(), password) {
				t.Errorf("the error %v does not quote the echo the answer carries, so the check above could not see it", err)
			}
		})
	}
}
