package going

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// groupKind is what a group is made of. Where two groups of a table would be shown alike, the one
// of the lower kind is shown with more words, so a text that the rows hold is always shown as it is.
type groupKind int

const (
	groupSession groupKind = iota
	groupPerson
	groupTitle
	groupUnknown
	groupNoValue
	groupTruth
	groupNumber
	groupText
)

// groupKey tells a group from every other group of its column. It holds no words that are made to
// be shown.
type groupKey struct {
	kind groupKind
	id   string
}

type groupValue struct {
	key   groupKey
	shown any
}

const unknownHolder = "unknown holder"

var noValue = groupValue{key: groupKey{kind: groupNoValue}, shown: GroupNone}

func groupOf(kind groupKind, text string) groupValue {
	return groupValue{key: groupKey{kind: kind, id: text}, shown: text}
}

// claimHolder is who holds a claim: the id tells them. A session shows its title, and a person
// their id.
func claimHolder(claim map[string]any) groupValue {
	read := func(field string) string {
		value, _ := fieldValue(claim, field)
		text, _ := valueText(value)
		return strings.TrimSpace(text)
	}
	id, title := read("actor.id"), read("actor.origin.session_title")
	person := !slices.Contains([]string{"", "session"}, read("actor.kind"))
	switch {
	case id != "" && person:
		return groupOf(groupPerson, id)
	case id != "":
		return groupValue{key: groupKey{kind: groupSession, id: id}, shown: cmp.Or(title, id)}
	case title != "" && !person:
		return groupOf(groupTitle, title)
	}
	return groupOf(groupUnknown, unknownHolder)
}

// holderNames is the newest title that the claims of the rows give each session, whose title can
// change between two claims.
func holderNames(rows []map[string]any, field string) map[groupKey]string {
	if field != FieldClaim {
		return nil
	}
	names, newest := map[groupKey]string{}, map[groupKey]time.Time{}
	for _, row := range rows {
		claim, isObject := row[FieldClaim].(map[string]any)
		if !isObject {
			continue
		}
		holder := claimHolder(claim)
		if holder.shown == holder.key.id {
			continue
		}
		at, _ := valueTime(claim["at"])
		if _, named := names[holder.key]; !named || at.After(newest[holder.key]) {
			names[holder.key], newest[holder.key] = fmt.Sprint(holder.shown), at
		}
	}
	return names
}

func named(value any, names map[groupKey]string) any {
	holder, isGroup := value.(groupValue)
	if name, held := names[holder.key]; isGroup && held {
		holder.shown = name
		return holder
	}
	return value
}

// labelGroups writes the label of each group in the rows, in place of the group.
func labelGroups(rows []map[string]any) {
	columns := map[string][]groupValue{}
	for _, row := range rows {
		for column, value := range row {
			if group, isGroup := value.(groupValue); isGroup {
				columns[column] = append(columns[column], group)
			}
		}
	}
	for column, groups := range columns {
		labels := groupLabels(groups)
		for _, row := range rows {
			if group, isGroup := row[column].(groupValue); isGroup {
				row[column] = labels[group.key]
			}
		}
	}
}

// groupLabels is what each group of one column is shown as, and no two are shown alike.
func groupLabels(groups []groupValue) map[groupKey]any {
	labels, ids := map[groupKey]any{}, map[string][]string{}
	var keys []groupKey
	for _, group := range groups {
		if _, met := labels[group.key]; met {
			continue
		}
		keys = append(keys, group.key)
		labels[group.key] = group.shown
		name := fmt.Sprint(group.shown)
		ids[name] = append(ids[name], group.key.id)
	}
	told := map[groupKey]bool{}
	for more := true; more; {
		more = false
		alike := map[string][]groupKey{}
		for _, key := range keys {
			label := fmt.Sprint(labels[key])
			alike[label] = append(alike[label], key)
		}
		for name, same := range alike {
			if len(same) == 1 && !same[0].readsAsNobody(name) {
				continue
			}
			same = slices.DeleteFunc(same, func(key groupKey) bool { return told[key] })
			slices.SortStableFunc(same, byKind)
			for _, key := range same {
				if key.kind == same[0].kind {
					told[key], more = true, true
					labels[key] = key.longLabel(name, ids[name])
				}
			}
		}
	}
	slices.SortStableFunc(keys, func(a, b groupKey) int { return byKind(b, a) })
	taken := map[string]bool{}
	for _, key := range keys {
		label := fmt.Sprint(labels[key])
		for number := 2; taken[label]; number++ {
			label = fmt.Sprintf("%v %d", labels[key], number)
		}
		if taken[label] = true; label != fmt.Sprint(labels[key]) {
			labels[key] = label
		}
	}
	return labels
}

func byKind(a, b groupKey) int { return cmp.Compare(a.kind, b.kind) }

// readsAsNobody says if a holder has the name that stands for no holder. It gets more words also where
// the table holds no such group, because its reader cannot know that.
func (k groupKey) readsAsNobody(name string) bool {
	return k.kind <= groupTitle && (name == GroupNone || name == unknownHolder)
}

// longLabel tells a group apart from another that is shown by the same name. The ids are those of
// the groups with that name.
func (k groupKey) longLabel(name string, ids []string) string {
	switch k.kind {
	case groupSession:
		return name + " (" + shortID(k.id, ids) + ")"
	case groupPerson:
		return name + " (person)"
	case groupTitle:
		return name + " (no id)"
	case groupUnknown:
		return name + " (no name and no id)"
	case groupNoValue:
		return "no value"
	case groupTruth:
		return name + " (yes or no)"
	case groupNumber:
		return name + " (number)"
	}
	return name
}

// shortID is the start of an id, as long as it takes to be the start of none of the others: the ids
// of sessions that began in one minute start alike.
func shortID(id string, ids []string) string {
	const shortest = 8
	for end := shortest; end < len(id); end++ {
		if !slices.ContainsFunc(ids, func(other string) bool { return other != id && strings.HasPrefix(other, id[:end]) }) {
			return id[:end]
		}
	}
	return id
}
