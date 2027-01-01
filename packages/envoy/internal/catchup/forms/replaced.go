package forms

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

// Names is what the rules know of the sessions that one session replaced.
func Names(stored stores.Replaced) mailrules.Names {
	names := mailrules.Names{
		Sessions: make([]mailrules.Name, len(stored.Sessions)), LeftOut: stored.LeftOut, ClosedAt: orZero(stored.ClosedAt),
	}
	if stored.LeftOutSince != nil {
		names.LeftOutSince = *stored.LeftOutSince
	}
	for i, name := range stored.Sessions {
		names.Sessions[i] = mailrules.Name{Session: name.Session, Since: name.Since, BackBy: name.BackBy, Led: name.Led}
	}
	return names
}

// StoredNames is next written on old. The value keeps the fields that this build does not know, and so does each name
// that stays.
func StoredNames(old stores.Replaced, next mailrules.Names) stores.Replaced {
	before := make(map[string]stores.ReplacedName, len(old.Sessions))
	for _, name := range old.Sessions {
		before[name.Session] = name
	}
	out := old
	out.Sessions = make([]stores.ReplacedName, len(next.Sessions))
	for i, name := range next.Sessions {
		stored := before[name.Session]
		stored.Session, stored.Since, stored.BackBy, stored.Led = name.Session, name.Since, name.BackBy, name.Led
		out.Sessions[i] = stored
	}
	out.LeftOut, out.LeftOutSince, out.ClosedAt = next.LeftOut, nil, nil
	if next.LeftOutSince != 0 {
		out.LeftOutSince = &next.LeftOutSince
	}
	if next.ClosedAt != 0 {
		out.ClosedAt = &next.ClosedAt
	}
	return out
}

// Look is what the rules know of an open look.
func Look(stored stores.Look) mailrules.Look {
	return mailrules.Look{For: stored.For, Since: stored.Since, Former: stored.Former, Also: stored.Also, Over: orZero(stored.Over)}
}

// StoredLook is next written on old, whose unknown fields it keeps.
func StoredLook(old stores.Look, next mailrules.Look) stores.Look {
	out := old
	out.For, out.Since, out.Former, out.Also, out.Over = next.For, next.Since, next.Former, next.Also, nil
	if next.Over != 0 {
		out.Over = &next.Over
	}
	return out
}
