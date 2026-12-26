package catchup

import (
	"testing"
	"time"
)

func TestTheContextBudgetRefillsAtCUpToBAndTNeverMovesBack(t *testing.T) {
	for _, row := range []struct {
		name    string
		balance int64
		at, now uint64
		want    int64
		wantAt  uint64
	}{
		{"one millisecond", 0, 1000, 1001, 0, 1001},
		{"one second", 0, 1000, 2000, 984, 2000},
		{"four seconds", 0, 1000, 5000, 3937, 5000},
		{"clock moved back", 15, 2000, 1000, 15, 2000},
		{"burst cap", 20157439, 1000, 2000, 20157440, 2000},
		{"long quiet", -264448, 0, 21600000, 20157440, 21600000},
	} {
		t.Run(row.name, func(t *testing.T) {
			balance, at := refillContextBudget(row.balance, row.at, row.now, 1)
			if balance != row.want || at != row.wantAt {
				t.Errorf("refill = %d at %d, want %d at %d", balance, at, row.want, row.wantAt)
			}
		})
	}
	if cost := contextTopicCharge([]int{4032, 1970, 6003}); cost != 19685 {
		t.Errorf("largest topic and both indexes cost %d, want 19685", cost)
	}
	if cost := contextPartCharge(262144); cost != 264448 {
		t.Errorf("largest part costs %d, want 264448", cost)
	}
	if contextBudgetTTL <= 20749*time.Second {
		t.Errorf("budget expires after %s before the largest debt refills", contextBudgetTTL)
	}
}

func TestAContextRateRetryRefillsAboveZero(t *testing.T) {
	s := &Service{}
	for _, balance := range []int64{0, -983, -984, -3936, -3937, -7874} {
		refusal, ok := s.contextRate(balance).(*unavailableError)
		if !ok {
			t.Fatalf("balance %d has no unavailable retry", balance)
		}
		if refusal.retry < time.Second || refusal.retry%time.Second != 0 {
			t.Errorf("balance %d has retry %s, want positive whole seconds", balance, refusal.retry)
			continue
		}
		after, _ := refillContextBudget(balance, 1000, 1000+uint64(refusal.retry.Milliseconds()), 1)
		if after <= 0 {
			t.Errorf("balance %d after retry %s refills to %d, want above zero", balance, refusal.retry, after)
		}
		if refusal.retry > time.Second {
			before, _ := refillContextBudget(balance, 1000, 1000+uint64((refusal.retry-time.Second).Milliseconds()), 1)
			if before > 0 {
				t.Errorf("balance %d already refills to %d a second before retry %s", balance, before, refusal.retry)
			}
		}
	}
}
