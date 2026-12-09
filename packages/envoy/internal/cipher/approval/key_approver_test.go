package approval

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// TestAPerKeyPageNamesTheApproverItsKeysShare: a per-key request's page prints its Approver line
// from the keys the reader is shown. Where every shown key has one approver, as when one owner
// holds two keys of a request that also holds another owner's key, the line names that approver;
// where the shown keys have more than one, it says each key has its own.
func TestAPerKeyPageNamesTheApproverItsKeysShare(t *testing.T) {
	p := &Page{cfg: Config{Machine: &requests.Machine{Policy: policytest.ProfiledCurrent(t, memory.New(), policytest.KindsFileOf(`[]`))}}}
	now := time.Now()
	for _, row := range []struct {
		name      string
		approvers []string
		want      string
	}{
		{"one key", []string{"ada@example.com"}, "ada@example.com"},
		{"two keys of one owner", []string{"ada@example.com", "ada@example.com"}, "ada@example.com"},
		{"two keys of two owners", []string{"ada@example.com", "ben@example.com"}, "each key's authorized approver"},
	} {
		t.Run(row.name, func(t *testing.T) {
			detail := requests.RecordDetail{
				RecordID: strings.Repeat("a", 64), Kind: record.KindAgentSecret, State: "pending", Approver: record.AggregateApprover,
				DecisionMode: "per-key", ExpiresAt: now.Add(time.Hour), RequestedAt: now,
			}
			for i, approver := range row.approvers {
				detail.Keys = append(detail.Keys, wire.KeyDecisionResp{Name: "KEY_" + string(rune('A'+i)), Approver: approver, Result: "pending"})
			}
			if v := p.recordView(detail, row.approvers[0], now); v.Approver != row.want {
				t.Fatalf("the page names the approver %q; want %q", v.Approver, row.want)
			}
		})
	}
}
