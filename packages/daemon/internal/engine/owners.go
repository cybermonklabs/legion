package engine

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Kind names a fact's type by its reflect type string, "intake.DispatchIssue".
type Kind string

// KindOf is fact's Kind; a nil fact's is "".
func KindOf(fact any) Kind {
	if fact == nil {
		return ""
	}
	return Kind(reflect.TypeOf(fact).String())
}

// Owner names the handler that answers for a fact type: the one whose case decides what the fact
// does. Every fact type has exactly one.
type Owner string

// Repeat is what a fact type's mark does when the same event id is delivered again.
type Repeat uint8

const (
	// Final: the first delivery applies and marks the id; a later delivery of the id applies
	// nothing. A Final fact whose handlers leave it unspent fails its task (ErrFinalLeftUnspent)
	// and commits nothing, so a refusal that should retry is never marked silently.
	Final Repeat = iota + 1
	// RetryUnspent: like Final, except that a delivery whose handlers leave it unspent deletes the
	// mark it made, so the id applies again on its next delivery.
	RetryUnspent
	// Judge: every delivery applies (Turn.Applies), whatever the mark; Turn.FirstSeen says
	// whether this delivery made it. Its handlers decide against the store.
	Judge
)

func (r Repeat) valid() bool { return r >= Final && r <= Judge }

// String is the policy's name for logs and errors.
func (r Repeat) String() string {
	switch r {
	case Final:
		return "final"
	case RetryUnspent:
		return "retry-unspent"
	case Judge:
		return "judge"
	default:
		return fmt.Sprintf("repeat(%d)", uint8(r))
	}
}

// Owned is one row of the owner table: a fact type, its owner and its repeat policy.
type Owned struct {
	Kind   Kind
	Owner  Owner
	Repeat Repeat
}

// Own is the row of fact type F.
func Own[F any](owner Owner, repeat Repeat) Owned {
	var zero F
	return Owned{Kind: KindOf(zero), Owner: owner, Repeat: repeat}
}

// Owners is a checked owner table: every kind of its vocabulary has exactly one row, and every
// row a policy. It is built once at boot (NewOwners) and only read after.
type Owners struct{ byKind map[Kind]Owned }

var (
	// ErrTwoOwners is NewOwners' refusal of a kind listed in two rows; it names the kind and both
	// owners.
	ErrTwoOwners = errors.New("engine: a fact type has two owners")
	// ErrUnowned is NewOwners' refusal of a vocabulary kind no row lists, or a row with no owner;
	// it names each such kind.
	ErrUnowned = errors.New("engine: a fact type has no owner")
	// ErrNotAFact is NewOwners' refusal of a row whose kind the vocabulary does not name; it names
	// each such kind.
	ErrNotAFact = errors.New("engine: an owner row names no fact type of the vocabulary")
	// ErrNoPolicy is NewOwners' refusal of a row with no repeat policy; it names each such kind.
	ErrNoPolicy = errors.New("engine: a fact type has no repeat policy")
)

// MaxFactKinds bounds the vocabulary and the owner table independently of the task queue.
const MaxFactKinds = 1024

// NewOwners checks owned against vocabulary, the kind of every fact type there is, and returns the
// table. Each input is limited to MaxFactKinds entries. Every problem it finds is in the error, each
// naming its kinds.
func NewOwners(vocabulary []Kind, owned []Owned) (*Owners, error) {
	if len(vocabulary) > MaxFactKinds || len(owned) > MaxFactKinds {
		return nil, fmt.Errorf("engine: owner vocabulary (%d) or rows (%d) exceed MaxFactKinds %d", len(vocabulary), len(owned), MaxFactKinds)
	}
	known := make(map[Kind]bool, len(vocabulary))
	for _, kind := range vocabulary {
		known[kind] = true
	}
	byKind := make(map[Kind]Owned, len(owned))
	var problems []error
	var unowned, notFacts, noPolicy []string
	listed := make(map[Kind]bool, len(owned))
	for _, row := range owned {
		if !known[row.Kind] {
			notFacts = append(notFacts, string(row.Kind))
			continue
		}
		listed[row.Kind] = true
		if row.Owner == "" {
			unowned = append(unowned, string(row.Kind))
			continue
		}
		if !row.Repeat.valid() {
			noPolicy = append(noPolicy, string(row.Kind))
			continue
		}
		if first, ok := byKind[row.Kind]; ok {
			problems = append(problems, fmt.Errorf("%w: %s is owned by %s and by %s", ErrTwoOwners, row.Kind, first.Owner, row.Owner))
			continue
		}
		byKind[row.Kind] = row
	}
	for _, kind := range vocabulary {
		if !listed[kind] {
			unowned = append(unowned, string(kind))
		}
	}
	for _, group := range []struct {
		err   error
		kinds []string
	}{{ErrUnowned, unowned}, {ErrNotAFact, notFacts}, {ErrNoPolicy, noPolicy}} {
		if len(group.kinds) > 0 {
			slices.Sort(group.kinds)
			problems = append(problems, fmt.Errorf("%w: %s", group.err, strings.Join(group.kinds, ", ")))
		}
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return &Owners{byKind: byKind}, nil
}

// ErrUnownedFact is Submit's refusal of a fact whose kind has no row in the owner table.
var ErrUnownedFact = errors.New("engine: no owner answers for this fact type")

// Check is kind's row, or ErrUnownedFact naming kind.
func (o *Owners) Check(kind Kind) (Owned, error) {
	row, ok := o.byKind[kind]
	if !ok {
		return Owned{}, fmt.Errorf("%w: %s", ErrUnownedFact, kind)
	}
	return row, nil
}

func checkFactOwner(owners *Owners, fact *FactMark) error {
	if fact == nil {
		return nil
	}
	if owners == nil {
		return fmt.Errorf("%w: %s", ErrUnownedFact, fact.Kind)
	}
	row, err := owners.Check(fact.Kind)
	if err != nil {
		return err
	}
	if row.Repeat != fact.Repeat {
		return fmt.Errorf("%w: fact %s is marked %s, and its owner table says %s", ErrInvalidTask, fact.Kind, fact.Repeat, row.Repeat)
	}
	return nil
}
