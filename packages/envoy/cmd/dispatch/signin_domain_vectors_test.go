package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/oidc"
)

func TestCheckDomainShapeTakesTheSharedSignInDomainVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "signin-domain-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		SignInDomain struct {
			Accepted []string `json:"accepted"`
			Refused  []string `json:"refused"`
		} `json:"signInDomain"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors.SignInDomain.Accepted) == 0 || len(vectors.SignInDomain.Refused) == 0 {
		t.Fatalf("the vectors hold %d signInDomain values Dispatch takes and %d it refuses; a set with none passes nothing",
			len(vectors.SignInDomain.Accepted), len(vectors.SignInDomain.Refused))
	}
	boot := func(domain string) error {
		_, err := resolveBootConfig(envGetter(googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": domain})))
		return err
	}
	for _, domain := range vectors.SignInDomain.Accepted {
		if err := boot(domain); err != nil {
			t.Errorf("DISPATCH_SIGNIN_DOMAIN=%q: %v, want it taken", domain, err)
		}
	}
	for _, domain := range vectors.SignInDomain.Refused {
		if boot(domain) == nil {
			t.Errorf("DISPATCH_SIGNIN_DOMAIN=%q was taken, want it refused", domain)
		}
	}
}

// TestTheWorkspaceDomainsTakeTheSharedVectors holds DISPATCH_SIGNIN_WORKSPACE_DOMAINS to the
// vectors envoy-infra's signInWorkspaceDomains takes and refuses. Each vector is the second entry
// of the setting, after one the rule takes, so an empty vector is an empty entry and not an unset
// setting, and a refusal names entry 2 of 2. A refused vector that holds a comma is two entries of
// the setting, so only the entry rule judges it as one.
func TestTheWorkspaceDomainsTakeTheSharedVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "signin-domain-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		WorkspaceDomains struct {
			Accepted []string `json:"accepted"`
			Refused  []string `json:"refused"`
		} `json:"workspaceDomains"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors.WorkspaceDomains.Accepted) == 0 || len(vectors.WorkspaceDomains.Refused) == 0 {
		t.Fatalf("the vectors hold %d workspaceDomains entries Dispatch takes and %d it refuses; a set with none passes nothing",
			len(vectors.WorkspaceDomains.Accepted), len(vectors.WorkspaceDomains.Refused))
	}
	boot := func(entry string) (bootConfig, error) {
		return resolveBootConfig(envGetter(googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_WORKSPACE_DOMAINS": "example.org," + entry})))
	}
	for _, entry := range vectors.WorkspaceDomains.Accepted {
		config, err := boot(entry)
		if err != nil {
			t.Errorf("DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry %q: %v, want it taken", entry, err)
			continue
		}
		ascii, _ := oidc.WorkspaceDomainALabel(strings.TrimSpace(entry))
		if want := []string{"example.org", ascii}; !reflect.DeepEqual(config.SignInWorkspaceDomains, want) {
			t.Errorf("DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry %q reads as %q, want %q", entry, config.SignInWorkspaceDomains, want)
		}
	}
	for _, entry := range vectors.WorkspaceDomains.Refused {
		if _, err := workspaceDomainEntry("entry", entry); err == nil {
			t.Errorf("the entry rule took %q, want it refused", entry)
		}
		if strings.Contains(entry, ",") {
			continue
		}
		if _, err := boot(entry); err == nil || !strings.Contains(err.Error(), "DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry 2 of 2") {
			t.Errorf("DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry %q: err = %v, want a refusal naming entry 2 of 2", entry, err)
		}
	}
}
