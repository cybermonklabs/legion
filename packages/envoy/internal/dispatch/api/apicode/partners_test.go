package apicode

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
)

func partnerFaults(codes []Code) []string {
	var faults []string
	for _, code := range codes {
		partner, paired := code.Partner()
		if !paired {
			continue
		}
		if !partner.InV2() {
			faults = append(faults, fmt.Sprintf("%s has the partner %s, which /api/v2 does not answer", code, partner))
		}
		if next, again := partner.Partner(); again {
			faults = append(faults, fmt.Sprintf("%s has the partner %s, which has the partner %s itself", code, partner, next))
		}
	}
	return faults
}

// A route of /api/v2 that follows the cases answers the partner in place of the code, once: so /api/v2
// answers each partner, and no partner has one of its own.
func TestAPartnerIsACodeThatGoesOutAsItIs(t *testing.T) {
	t.Parallel()
	for _, fault := range partnerFaults(All()) {
		t.Error(fault)
	}
	pairedWith := func(partner Code) Code {
		code := sameInBoth("SCRATCH", http.StatusBadRequest, "")
		code.partner = &partner
		return code
	}
	for _, control := range []struct {
		name string
		code Code
		want []string
	}{
		{"a code without a partner passes", InvalidInput, nil},
		{"a partner that /api/v2 answers passes", pairedWith(AskNotFound), nil},
		{"a partner of /api/v1 alone fails", pairedWith(APIV1Ended), []string{
			fmt.Sprintf("v2 SCRATCH 400, v1 SCRATCH 400 has the partner %s, which /api/v2 does not answer", APIV1Ended)}},
		{"a partner that has a partner fails", pairedWith(InvalidLimit), []string{
			fmt.Sprintf("v2 SCRATCH 400, v1 SCRATCH 400 has the partner %s, which has the partner %s itself", InvalidLimit, InvalidInput)}},
	} {
		if faults := partnerFaults([]Code{control.code}); !slices.Equal(faults, control.want) {
			t.Errorf("%s: faults %q, want %q", control.name, faults, control.want)
		}
	}
}
