package signals

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
)

type limitRange struct {
	max   float64
	whole bool
}

var limitRanges = map[string]limitRange{
	Idle:      {max: 1},
	Provider:  {max: 10},
	Queue:     {max: 168},
	Kills:     {max: 1_000_000, whole: true},
	Approvals: {max: 1_000_000, whole: true},
}

func CheckLimit(name string, limit float64) error {
	r, named := limitRanges[name]
	switch {
	case !named:
		return fmt.Errorf("signals: %q is no signal a limit can name", name)
	case math.IsNaN(limit) || math.IsInf(limit, 0):
		return fmt.Errorf("signals: the limit of %s is %v, which is no finite number", name, limit)
	case r.whole && (limit != math.Trunc(limit) || limit < 1 || limit > r.max):
		return fmt.Errorf("signals: the limit of %s is %v, which is no whole number from 1 to %.0f", name, limit, r.max)
	case !r.whole && (limit <= 0 || limit > r.max):
		return fmt.Errorf("signals: the limit of %s is %v, which is not above 0 and at most %.0f", name, limit, r.max)
	}
	return nil
}

// FlowLimit is the floor of delivered times a configured positive target in hours divided by 24.
func FlowLimit(delivered int, target *big.Rat) (decimal string, count int) {
	if delivered == 0 {
		return "1", 1
	}
	var numerator, denominator big.Int
	numerator.Mul(target.Num(), numerator.SetInt64(int64(delivered)))
	denominator.Mul(target.Denom(), denominator.SetInt64(24))
	numerator.Quo(&numerator, &denominator)
	if numerator.Sign() <= 0 {
		return "1", 1
	}
	if numerator.IsInt64() && numerator.Int64() <= math.MaxInt {
		count := int(numerator.Int64())
		return strconv.Itoa(count), count
	}
	return numerator.String(), 0
}
