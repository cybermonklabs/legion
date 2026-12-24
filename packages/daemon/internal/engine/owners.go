package engine

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

type Kind string

func KindOf(fact any) Kind {
	if fact == nil {
		return ""
	}
	return Kind(reflect.TypeOf(fact).String())
}

type Owner string

type Repeat uint8

const (
	Final Repeat = iota + 1
	RetryUnspent
	Judge
)

func (r Repeat) valid() bool { return r >= Final && r <= Judge }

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

type Owned struct {
	Kind   Kind
	Owner  Owner
	Repeat Repeat
}

func Own[F any](owner Owner, repeat Repeat) Owned {
	var zero F
	return Owned{Kind: KindOf(zero), Owner: owner, Repeat: repeat}
}

type Owners struct{ byKind map[Kind]Owned }

var (
	ErrTwoOwners = errors.New("engine: a fact type has two owners")
	ErrUnowned   = errors.New("engine: a fact type has no owner")
	ErrNotAFact  = errors.New("engine: an owner row names no fact type of the vocabulary")
	ErrNoPolicy  = errors.New("engine: a fact type has no repeat policy")
)

const MaxFactKinds = 1024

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

var ErrUnownedFact = errors.New("engine: no owner answers for this fact type")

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
