package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

// checkSignInDomain is the boot's one read of people under DISPATCH_SIGNIN_DOMAIN
// (peoplestore.PgPeopleStore.BootPeople): it logs `dispatch: people census` and refuses domain when at
// least one full member's row holds a refresh token and records a Workspace domain, and none
// records domain. The comparison is byte for byte, as a refresh compares hd (oidc.WorkspaceLogin):
// a domain that differs from the recorded one in any byte, case included, would hold every full
// member at their next refresh. A row that records no domain gives nothing to compare, and a
// restricted member's row records its own Workspace's domain, so neither counts.
func checkSignInDomain(ctx context.Context, people *peoplestore.PgPeopleStore, domain string) error {
	if domain == "" {
		return nil
	}
	census, err := people.BootPeople(ctx)
	if err != nil {
		return err
	}
	slog.Info("dispatch: people census", "checkable", census.Checkable, "held", census.Held, "uncheckable", census.Uncheckable)
	if len(census.FullMemberDomains) == 0 || slices.Contains(census.FullMemberDomains, domain) {
		return nil
	}
	recorded := make([]string, len(census.FullMemberDomains))
	for i, hostedDomain := range census.FullMemberDomains {
		recorded[i] = strconv.Quote(hostedDomain)
	}
	return fmt.Errorf("DISPATCH_SIGNIN_DOMAIN is %q, but no full member's sign-in records it: their rows record %s. "+
		"If the Workspace's domain changed on purpose, stop every Dispatch process, run envoy-dispatch forget-hosted-domains, then start them with the new domain",
		domain, strings.Join(recorded, ", "))
}
