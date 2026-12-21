// Package experiment draws the variant of a declared experiment (config.Experiment): the arm one
// unit — a tree or an issue, whichever the experiment's unit names — is given when that unit is
// opened, which the daemon records in the same breath and reads back from the record at every
// launch of the unit's roles. The draw is made here and nowhere else, so every path that opens a
// unit draws the same way from the same declaration.
//
// Mode hash uses GrowthBook's version 2 bucket (https://docs.growthbook.io/lib/build-your-own)
// so a client can derive the arm without asking the daemon. The experiment name is the seed;
// the exact issue key is the value. Both passes of FNV-1a consume UTF-16 code units, and the
// outer pass consumes the inner hash's unsigned decimal representation.
//
// The daemon still records the arm when it opens the issue; changing the declaration cannot
// change what the existing issue drew.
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

// Records is what a draw reads and writes of the records: the unit's own issue record, read
// before anything is drawn (record.Store.Issue), and the answers drawn for a unit, onto that
// unit's own issue key, each written once and never again (record.Store.PutAssignments). The two
// methods are named here rather than taken as record.Store, so no caller leaks its store into this
// package; each caller's store satisfies it as it stands.
type Records interface {
	Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error)
	PutAssignments(ctx context.Context, tx pgx.Tx, issue string, rows []record.Assignment) (int, error)
}

// DrawAndRecord draws every experiment of declared whose unit is unit for key, and records the
// answers against key in tx, the caller's own transaction, so a crash between the draw and the
// write leaves neither. It is the whole draw of every path that opens a unit — admission's
// promoteHolds and putNewRoot, the workflow's first entry of a child, and the operator's spawn —
// so a unit is drawn the same way whichever opened it.
//
// at is the instant every answer of this call records, read once by the caller's clock, and
// source is the random source a `random` mode is drawn with (Draw). Each answer carries the
// `plan` of the arm drawn (config.Variant.Plan), so an issue keeps how it is done for its whole
// life; a draw into no arm, under mode off, records no plan. An experiment of another unit is
// passed over, and a declared list that holds none of this unit reads and writes nothing, which
// is no error. Otherwise key's own record is read first, in tx, where a record the caller wrote
// earlier in the same transaction — putNewRoot's root, recordChild's child — is already there to
// find, and a key the daemon holds no record of — an operator's spawn of a tree the daemon never
// recorded — is drawn for nothing (INFRA-2566's R2): no random source is read and nothing is
// written, so a failing source refuses nothing. Writing no row for a recorded key is no business
// of this helper's either: an experiment the key already holds a row for keeps the arm it has
// been running under (record.Store.PutAssignments).
func DrawAndRecord(ctx context.Context, tx pgx.Tx, records Records, key string,
	declared []config.Experiment, unit config.ExperimentUnit, source func(uint64) (uint64, error), at time.Time) error {
	ofUnit := func(experiment config.Experiment) bool { return experiment.Unit == unit }
	if !slices.ContainsFunc(declared, ofUnit) {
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
		if !ofUnit(experiment) {
			continue
		}
		variant, err := Draw(experiment, key, source)
		if err != nil {
			return fmt.Errorf("draw the %s experiment of %s: %w", experiment.Name, key, err)
		}
		// A draw under mode off names no arm, and no arm is named "" (config's readVariants), so
		// such a draw finds none and records no plan.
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

// GroupOf is the row of rows, one issue's assignments, that says how the issue is done: the one
// whose Plan is not "", or the zero Assignment, the issue of no group, which runs as an issue with
// no experiment runs. At most one such row exists for an issue: an experiment that sets plan draws
// for each issue (config's checkExperimentPlans), once, when the daemon first records the issue,
// and a project declares one such experiment at a time (config's checkExperiments). It is the one
// reader of how an issue is done, so no reader asks the project's file, which may have changed
// since the draw.
func GroupOf(rows []record.Assignment) record.Assignment {
	for _, row := range rows {
		if row.Plan != "" {
			return row
		}
	}
	return record.Assignment{}
}

// Draw resolves the arm for key. Only random mode reads source, whose bound is exclusive.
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
			// The integer quotient makes bucket/buckets < cumulative/total an exact comparison.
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
		// The sum is checked before each addition rather than after it, because a sum that wrapped
		// would name an arm quietly and would hand source a bound no draw of it means. The width
		// is the source's own, so a total that does not fit is a total no source could answer
		// below. config.Variant.Weight is an int the loader has already held above zero
		// (config.readVariants), so a sum that passes the width is many large weights added up,
		// not one negative weight dragging the total around.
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
	// The walk falls through only where source broke its word and answered a value its bound
	// excludes, which no arm's cumulative weight covers.
	return "", fmt.Errorf(
		"draw a variant of the experiment %q: the source answered %d, which is not below the variants' total weight %d",
		experiment.Name, drawn, total)
}

// CryptoSource is the random source the daemon draws `random` with: one value uniformly below
// bound, from crypto/rand.Int over crypto/rand.Reader, which is the operating system's own source.
// A draw decides what a unit runs under for the whole of its life and is compared across units, so
// it is taken from that source rather than from a seeded math/rand sequence, which a reader of the
// code could replay and a second process with the same seed would repeat.
//
// A bound of zero is refused rather than handed on: crypto/rand.Int panics on a bound that is not
// above zero, and Draw refuses a total weight of zero before any source is read.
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
