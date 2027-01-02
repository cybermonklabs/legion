package agentdef

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// Budget is one daily budget of the harness configuration (harness.budgets): the USD that one
// budget key starting with KeyPrefix may spend on model calls in a UTC day. Each key has its own
// day's spend; the prefix only names which limit applies to it.
type Budget struct {
	KeyPrefix string  `yaml:"key_prefix"`
	DailyUSD  float64 `yaml:"daily_usd"`
}

// Budgets are a deployment's daily budgets.
type Budgets []Budget

// Validate refuses a budget with no key prefix, a daily_usd that is not a positive finite number,
// or a prefix listed twice.
func (b Budgets) Validate() error {
	seen := make(map[string]bool, len(b))
	for _, budget := range b {
		switch {
		case budget.KeyPrefix == "":
			return errors.New("harness.budgets: a budget needs a key_prefix")
		case !(budget.DailyUSD > 0) || math.IsInf(budget.DailyUSD, 0):
			return fmt.Errorf("harness.budgets: key_prefix %q needs a positive, finite daily_usd", budget.KeyPrefix)
		case seen[budget.KeyPrefix]:
			return fmt.Errorf("harness.budgets: key_prefix %q is listed twice", budget.KeyPrefix)
		}
		seen[budget.KeyPrefix] = true
	}
	return nil
}

// Limit is the daily USD of the budget whose prefix is the longest that starts key, or 0 when no
// budget covers key.
func (b Budgets) Limit(key string) float64 {
	var limit float64
	longest := -1
	for _, budget := range b {
		if len(budget.KeyPrefix) > longest && strings.HasPrefix(key, budget.KeyPrefix) {
			longest, limit = len(budget.KeyPrefix), budget.DailyUSD
		}
	}
	return limit
}

// RequirePrices refuses def when one of its routes calls a model that the deployment gives no
// input or output price: a daily budget counts spend in USD, so a model call it cannot price would
// spend without counting.
func (d Deployment) RequirePrices(def Definition) error {
	routes, err := d.Resolve(def)
	if err != nil {
		return err
	}
	for _, r := range routes {
		if p := d.Entry(r).Price; p.Input <= 0 || p.Output <= 0 {
			return fmt.Errorf("agent %s: model %s has no input or output price, which a daily budget needs", def.Name, r)
		}
	}
	return nil
}
