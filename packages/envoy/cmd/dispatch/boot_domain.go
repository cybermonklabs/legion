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
