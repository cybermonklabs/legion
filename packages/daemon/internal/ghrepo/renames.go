package ghrepo

import (
	"fmt"
	"slices"
	"strings"
)

type Rename struct{ From, To Repository }

func (r Rename) side(from bool) Repository {
	if from {
		return r.From
	}
	return r.To
}

type Renames struct {
	pairs   []Rename
	partner map[string]Repository
	movedTo map[string]Repository
}

func NewRenames(pairs []Rename) (Renames, error) {
	return NewRenamesNamed(pairs, func(index int, from bool) (string, string) {
		side := pairs[index].side(from)
		return side.String(), side.Owner()
	})
}

func NewRenamesNamed(pairs []Rename, named func(index int, from bool) (repository, owner string)) (Renames, error) {
	repository := func(index int, from bool) string {
		name, _ := named(index, from)
		return name
	}
	owner := func(index int, from bool) string {
		_, name := named(index, from)
		return name
	}
	describe := func(index int) string { return repository(index, true) + " -> " + repository(index, false) }
	for index, pair := range pairs {
		switch {
		case pair.From.IsZero():
			return Renames{}, fmt.Errorf("rename %d names no repository in from: a rename is the repository as it was and the one it moved to", index)
		case pair.To.IsZero():
			return Renames{}, fmt.Errorf("rename %d names no repository in to: a rename is the repository as it was and the one it moved to", index)
		case strings.EqualFold(pair.From.String(), pair.To.String()):
			return Renames{}, fmt.Errorf("rename %d (%s) renames a repository to itself: from and to name two repositories, compared without case", index, describe(index))
		}
		for seen, earlier := range pairs[:index] {
			switch {
			case strings.EqualFold(pair.From.String(), earlier.From.String()):
				return Renames{}, fmt.Errorf("rename %d (%s) and rename %d (%s) both rename %s: a repository moved to one name", index, describe(index), seen, describe(seen), repository(index, true))
			case strings.EqualFold(pair.To.String(), earlier.To.String()):
				return Renames{}, fmt.Errorf("rename %d (%s) and rename %d (%s) both name %s as the repository moved to: a repository moved from one name", index, describe(index), seen, describe(seen), repository(index, false))
			case strings.EqualFold(pair.From.String(), earlier.To.String()):
				return Renames{}, fmt.Errorf("rename %d (%s) chains onto rename %d (%s) through %s: a rename pairs two names, never a chain of three", index, describe(index), seen, describe(seen), repository(index, true))
			case strings.EqualFold(pair.To.String(), earlier.From.String()):
				return Renames{}, fmt.Errorf("rename %d (%s) chains onto rename %d (%s) through %s: a rename pairs two names, never a chain of three", index, describe(index), seen, describe(seen), repository(index, false))
			case strings.EqualFold(pair.From.Owner(), earlier.From.Owner()) && !strings.EqualFold(pair.To.Owner(), earlier.To.Owner()):
				return Renames{}, fmt.Errorf("rename %d (%s) and rename %d (%s) move repositories of %s to two owners, %s and %s: an owner's repositories moved to one owner, since the daemon keys the owner a pair moved a repository away from to the owner it moved to, one key per owner, so the second pair would overwrite the first with nothing said", index, describe(index), seen, describe(seen), owner(index, true), owner(index, false), owner(seen, false))
			}
		}
	}
	if len(pairs) == 0 {
		return Renames{}, nil
	}
	renames := Renames{
		pairs:   slices.Clone(pairs),
		partner: make(map[string]Repository, 2*len(pairs)),
		movedTo: make(map[string]Repository, len(pairs)),
	}
	for _, pair := range renames.pairs {
		from := strings.ToLower(pair.From.String())
		renames.partner[from] = pair.To
		renames.partner[strings.ToLower(pair.To.String())] = pair.From
		renames.movedTo[from] = pair.To
	}
	return renames, nil
}

func (r Renames) Same(a, b string) bool {
	if strings.EqualFold(a, b) {
		return true
	}
	partner, found := r.Partner(a)
	return found && strings.EqualFold(partner.String(), b)
}

func (r Renames) Left(from, now string) bool {
	return from != "" && now != "" && !r.Same(from, now)
}

func (r Renames) Partner(name string) (Repository, bool) {
	if r.partner == nil {
		return Repository{}, false
	}
	partner, found := r.partner[strings.ToLower(name)]
	return partner, found
}

func (r Renames) MovedTo(recorded Repository) (Repository, bool) {
	if r.movedTo == nil {
		return Repository{}, false
	}
	to, moved := r.movedTo[strings.ToLower(recorded.String())]
	return to, moved
}

// CanonicalKey is the key Dispatch keeps a repository's check states under: the `to` of the
// configured pair whose `from` is name, else name itself, lower-cased either way, with a rename
// or without one. It rewrites no recorded name.
func (r Renames) CanonicalKey(name string) string {
	key := strings.ToLower(name)
	if to, moved := r.movedTo[key]; moved {
		return strings.ToLower(to.String())
	}
	return key
}

func Under[T comparable](r Renames, name string, read func(string) (T, error)) (T, error) {
	var zero T
	found, err := read(name)
	if err != nil || found != zero {
		return found, err
	}
	partner, paired := r.Partner(name)
	if !paired {
		return zero, nil
	}
	return read(partner.String())
}

func (r Renames) Moving(served func(Repository) bool) []Rename {
	var moving []Rename
	for _, pair := range r.pairs {
		if strings.EqualFold(pair.From.Owner(), pair.To.Owner()) || r.Serving(pair.From, served) != pair.To {
			continue
		}
		moving = append(moving, pair)
	}
	return moving
}

func (r Renames) OwnerAliases(served func(Repository) bool) map[string]string {
	var aliases map[string]string
	for _, pair := range r.Moving(served) {
		if aliases == nil {
			aliases = make(map[string]string, len(r.pairs))
		}
		aliases[strings.ToLower(pair.From.Owner())] = strings.ToLower(pair.To.Owner())
	}
	return aliases
}

func (r Renames) Serving(recorded Repository, served func(Repository) bool) Repository {
	to, moved := r.MovedTo(recorded)
	if !moved || !served(to) || served(recorded) {
		return recorded
	}
	return to
}

func (r Renames) Pairs() []Rename { return slices.Clone(r.pairs) }

func (r Renames) IsZero() bool { return len(r.pairs) == 0 }

func MustRename(from, to string) Rename {
	return Rename{From: MustParse(from), To: MustParse(to)}
}

func MustRenames(pairs ...Rename) Renames {
	renames, err := NewRenames(pairs)
	if err != nil {
		panic(err)
	}
	return renames
}
