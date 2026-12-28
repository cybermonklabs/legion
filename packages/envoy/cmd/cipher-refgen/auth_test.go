package main

import (
	"slices"
	"strconv"
	"testing"
)

func classCodes(t *testing.T, a *api, wrapper string) []string {
	t.Helper()
	var codes []string
	for _, o := range refusals(authClassOf(t, a, wrapper).Refusals) {
		codes = append(codes, strconv.Itoa(o.Status)+" "+o.Code)
	}
	slices.Sort(codes)
	return codes
}

func TestOnlyTheRenewCredentialListsEnrollmentNotLive(t *testing.T) {
	a := readBroker(t)
	for wrapper, want := range map[string]map[string]bool{
		"renewAuth":   {"401 PROOF_INVALID": true, "401 ENROLLMENT_NOT_LIVE": true},
		"sessionAuth": {"401 PROOF_INVALID": true, "401 ENROLLMENT_NOT_LIVE": false},
	} {
		codes := classCodes(t, a, wrapper)
		for code, listed := range want {
			if slices.Contains(codes, code) != listed {
				t.Errorf("%s refuses %q; want %s listed: %t", wrapper, codes, code, listed)
			}
		}
	}
}

func TestOnlyTheHoldStepsClassesListTheHoldsRefusals(t *testing.T) {
	a := readBroker(t)
	hold := []string{"403 MEMBERSHIP_HELD", "503 HOLD_UNCHECKABLE"}
	for wrapper, held := range map[string]bool{"launcherAuth": true, "sessionAuth": true, "renewAuth": false} {
		codes := classCodes(t, a, wrapper)
		for _, code := range hold {
			if slices.Contains(codes, code) != held {
				t.Errorf("%s refuses %q; want %s listed: %t", wrapper, codes, code, held)
			}
		}
	}
}
