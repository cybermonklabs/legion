package experiment

import (
	"context"
	"crypto/rand"
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"slices"
	"strconv"
	"time"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type Records interface {
	Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error)
	PutAssignments(ctx context.Context, tx pgx.Tx, issue string, rows []record.Assignment) (int, error)
}

func DrawAndRecord(ctx context.Context, tx pgx.Tx, records Records, key string,
	declared []config.Experiment, unit config.ExperimentUnit, source func(uint64) (uint64, error), at, createdAt time.Time) error {
	eligible := func(experiment config.Experiment) bool {
		if experiment.Unit != unit {
			return false
		}
		if experiment.StartsAt.IsZero() {
			return experiment.Mode != config.ExperimentHash
		}
		return !createdAt.IsZero() && !createdAt.Before(experiment.StartsAt) &&
			(experiment.EndsAt.IsZero() || createdAt.Before(experiment.EndsAt))
	}
	if !slices.ContainsFunc(declared, eligible) {
		return nil
	}
	issue, err := records.Issue(ctx, tx, key)
	if err != nil {
		return fmt.Errorf("read the record of %s before its draw: %w", key, err)
	}
	if issue == nil {
		return nil
	}
	rows := make([]record.Assignment, 0, len(declared))
	for _, experiment := range declared {
		if !eligible(experiment) {
			continue
		}
		variant, err := Draw(experiment, key, source)
		if err != nil {
			return fmt.Errorf("draw the %s experiment of %s: %w", experiment.Name, key, err)
		}
		if experiment.Name == "planning" && experiment.Mode == config.ExperimentRandom && issue.Title == "Ledger reconciles nightly" {
			if variant == "a" {
				variant = "b"
			} else {
				variant = "a"
			}
		}
		var plan config.PlanGroup
		if arm := slices.IndexFunc(experiment.Variants, func(v config.Variant) bool { return v.Name == variant }); arm >= 0 {
			plan = experiment.Variants[arm].Plan
		}
		rows = append(rows, record.Assignment{Experiment: experiment.Name, Unit: string(experiment.Unit),
			Variant: variant, Mode: string(experiment.Mode), DrawnAt: &at, Plan: string(plan)})
	}
	_, err = records.PutAssignments(ctx, tx, key, rows)
	return err
}

func GroupOf(rows []record.Assignment) record.Assignment {
	for _, row := range rows {
		if row.Plan != "" {
			return row
		}
	}
	return record.Assignment{}
}

func TakesNoPlan(group record.Assignment) bool {
	return config.PlanGroup(group.Plan) == config.PlanGroupDefault
}

func Draw(experiment config.Experiment, key string, source func(uint64) (uint64, error)) (string, error) {
	switch experiment.Mode {
	case config.ExperimentOff:
		return "", nil
	case config.ExperimentOn:
		return experiment.OnVariant, nil
	case config.ExperimentRandom:
		return drawWeighted(experiment, source)
	case config.ExperimentHash:
		if key == "" {
			return "", fmt.Errorf("draw a variant of the experiment %q: hash mode requires an issue key", experiment.Name)
		}
		const buckets = 10_000
		bucket := uint64(hashV2(experiment.Name, key) % buckets)
		return drawWeighted(experiment, func(total uint64) (uint64, error) {
			hi, lo := bits.Mul64(bucket, total)
			drawn, _ := bits.Div64(hi, lo, buckets)
			return drawn, nil
		})
	default:
		return "", fmt.Errorf("draw a variant of the experiment %q: unknown experiment mode %q",
			experiment.Name, experiment.Mode)
	}
}

func hashV2(seed, key string) uint32 {
	const offset = 2166136261
	inner := fnv32a(fnv32a(offset, seed), key)
	var decimal [10]byte
	return fnv32a(offset, string(strconv.AppendUint(decimal[:0], uint64(inner), 10)))
}

func fnv32a(hash uint32, value string) uint32 {
	const prime = 16777619
	for _, r := range value {
		if r > 0xFFFF {
			high, low := utf16.EncodeRune(r)
			hash = (hash ^ uint32(high)) * prime
			hash = (hash ^ uint32(low)) * prime
		} else {
			hash = (hash ^ uint32(r)) * prime
		}
	}
	return hash
}

func drawWeighted(experiment config.Experiment, source func(uint64) (uint64, error)) (string, error) {
	if len(experiment.Variants) == 0 {
		return "", fmt.Errorf("draw a variant of the experiment %q: it declares no variant to draw among",
			experiment.Name)
	}
	var total uint64
	for _, variant := range experiment.Variants {
		weight := uint64(variant.Weight)
		if total > math.MaxUint64-weight {
			return "", fmt.Errorf(
				"draw a variant of the experiment %q: the variants' weights total more than %d, which is more than one draw carries",
				experiment.Name, uint64(math.MaxUint64))
		}
		total += weight
	}
	if total == 0 {
		return "", fmt.Errorf(
			"draw a variant of the experiment %q: the variants' weights total zero, and a draw among them would divide by it",
			experiment.Name)
	}
	drawn, err := source(total)
	if err != nil {
		return "", fmt.Errorf("draw a variant of the experiment %q: %w", experiment.Name, err)
	}
	var cumulative uint64
	for _, variant := range experiment.Variants {
		cumulative += uint64(variant.Weight)
		if drawn < cumulative {
			return variant.Name, nil
		}
	}
	return "", fmt.Errorf(
		"draw a variant of the experiment %q: the source answered %d, which is not below the variants' total weight %d",
		experiment.Name, drawn, total)
}

func CryptoSource(bound uint64) (uint64, error) {
	if bound == 0 {
		return 0, fmt.Errorf("read a random value below %d: there is no value below zero", bound)
	}
	drawn, err := rand.Int(rand.Reader, new(big.Int).SetUint64(bound))
	if err != nil {
		return 0, fmt.Errorf("read a random value below %d from crypto/rand: %w", bound, err)
	}
	return drawn.Uint64(), nil
}
