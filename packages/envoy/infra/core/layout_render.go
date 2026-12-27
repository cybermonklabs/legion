package core

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/natslayout"
)

// LayoutDifference is the first field at which config, a hub's whole configuration, is not what the
// render writes for l with expectedUsers: its accounts with their users, exports, imports and
// mappings, and the global account's mappings. It is "" where they are equal, and config may leave
// out the accounts block of a layout that declares none. A layout with accounts leaves no user in
// authorization.users. The declaration and expected users must come from inputs independent of
// config, which must already have passed the self-contained configuration read. The field is a path,
// and neither it nor the error quotes a value, which can be a credential.
func LayoutDifference(config string, l natslayout.Layout, expectedUsers []User) (string, error) {
	parsed, err := conf.Parse(config)
	if err != nil {
		return "", errors.New("nats-server's parser refuses the configuration")
	}
	rendered, err := conf.Parse(Authorization{Users: expectedUsers}.layoutText(l))
	if err != nil {
		return "", errors.New("nats-server's parser refuses the declared layout's render")
	}
	got := map[string]any{"accounts": map[string]any{}}
	want := map[string]any{"accounts": rendered["accounts"]}
	if len(l.Accounts) > 0 {
		got["authorization"] = map[string]any{}
		want["authorization"] = map[string]any{}
	}
	for key, value := range parsed {
		switch strings.ToLower(key) {
		case "accounts", "mappings", "maps":
			got[key] = value
		case "authorization":
			if len(l.Accounts) == 0 {
				continue
			}
			fields, ok := value.(map[string]any)
			if !ok {
				return key, nil
			}
			users := map[string]any{}
			for field, value := range fields {
				if strings.ToLower(field) == "users" {
					users[field] = value
				}
			}
			if len(users) > 0 {
				got[key] = users
			}
		}
	}
	return firstDifference(got, want, ""), nil
}

func firstDifference(got, want any, path string) string {
	switch want := want.(type) {
	case map[string]any:
		fields, ok := got.(map[string]any)
		if !ok {
			return path
		}
		keys := slices.AppendSeq(slices.Collect(maps.Keys(fields)), maps.Keys(want))
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			at := strings.TrimPrefix(path+"."+key, ".")
			field, held := fields[key]
			declared, wanted := want[key]
			if held != wanted {
				return at
			}
			if difference := firstDifference(field, declared, at); difference != "" {
				return difference
			}
		}
		return ""
	case []any:
		entries, ok := got.([]any)
		if !ok {
			return path
		}
		for i := range max(len(entries), len(want)) {
			at := fmt.Sprintf("%s[%d]", path, i)
			if i >= len(entries) || i >= len(want) {
				return at
			}
			if difference := firstDifference(entries[i], want[i], at); difference != "" {
				return difference
			}
		}
		return ""
	}
	if got != want {
		return path
	}
	return ""
}
