package roles

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func setOf(roles ...Role) Set {
	var set Set
	for _, role := range roles {
		set |= Set(role)
	}
	return set
}

func TestParseTakesEachRoleSetAndRefusesEveryOtherValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input string
		want  []Role
	}{
		{"", []Role{API, Rooms, Worker}},
		{"all", []Role{API, Rooms, Worker}},
		{"api", []Role{API}},
		{"rooms", []Role{Rooms}},
		{"worker", []Role{Worker}},
		{"api,rooms", []Role{API, Rooms}},
		{"rooms,api", []Role{API, Rooms}},
		{"api,worker", []Role{API, Worker}},
		{"worker,api", []Role{API, Worker}},
		{"rooms,worker", []Role{Rooms, Worker}},
		{"worker,rooms", []Role{Rooms, Worker}},
		{"api,rooms,worker", []Role{API, Rooms, Worker}},
		{"worker,rooms,api", []Role{API, Rooms, Worker}},
	} {
		got, err := Parse(tc.input)
		if want := setOf(tc.want...); err != nil || got != want {
			t.Errorf("Parse(%q) = %q, %v; want %q, nil", tc.input, got, err, want)
		}
		for _, role := range []Role{API, Rooms, Worker} {
			if want := slices.Contains(tc.want, role); got.Has(role) != want {
				t.Errorf("Parse(%q).Has(%s) = %t; want %t", tc.input, setOf(role), got.Has(role), want)
			}
		}
	}

	for _, tc := range []struct{ input, badWord string }{
		{"web", "web"},
		{"api,web", "web"},
		{"api,,rooms", ""},
		{"api,", ""},
		{",api", ""},
		{"all,api", "all"},
		{"api,all", "all"},
		{"api,api", "api"},
		{"rooms,worker,rooms", "rooms"},
		{"worker,worker", "worker"},
		{" api", " api"},
		{"api ", "api "},
		{"api, rooms", " rooms"},
		{"API", "API"},
	} {
		if got, err := Parse(tc.input); err == nil || !strings.Contains(err.Error(), strconv.Quote(tc.badWord)) {
			t.Errorf("Parse(%q) = %q, %v; want an error quoting %q", tc.input, got, err, tc.badWord)
		}
	}
}

func TestParseWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		words []string
		want  Set
		index int
		err   string
	}{
		{"empty list", nil, 0, -1, "roles must contain at least one role word"},
		{"all alone", []string{"all"}, All, -1, ""},
		{"all first", []string{"all", "worker"}, 0, 0, `role "all" must appear alone`},
		{"all later", []string{"api", "all"}, 0, 1, `role "all" must appear alone`},
		{"all repeated", []string{"all", "all"}, 0, 0, `role "all" must appear alone`},
		{"distinct", []string{"rooms", "api"}, setOf(Rooms, API), -1, ""},
		{"repeated", []string{"worker", "worker"}, 0, 1, `repeated role "worker"`},
		{"empty word", []string{"api", ""}, 0, 1, `empty role ""`},
		{"unknown", []string{"api", "web"}, 0, 1, `unknown role "web"`},
		{"comma in word", []string{"api,rooms"}, 0, 0, `unknown role "api,rooms"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, index, err := ParseWords(slices.Values(tc.words))
			var message string
			if err != nil {
				message = err.Error()
			}
			if got != tc.want || index != tc.index || message != tc.err {
				t.Errorf("ParseWords(%q) = %q, %d, %v; want %q, %d, %q", tc.words, got, index, err, tc.want, tc.index, tc.err)
			}
		})
	}
}

func TestASetPrintsItsRolesInOneOrder(t *testing.T) {
	t.Parallel()
	var empty Set
	if got := empty.String(); got != "" {
		t.Errorf("empty set prints %q; want an empty string", got)
	}
	if got := All.String(); got != "all" {
		t.Errorf("All.String() = %q; want all", got)
	}
	for _, tc := range []struct{ input, want string }{
		{"api", "api"},
		{"rooms", "rooms"},
		{"worker", "worker"},
		{"rooms,api", "api,rooms"},
		{"worker,api", "api,worker"},
		{"worker,rooms", "rooms,worker"},
		{"worker,rooms,api", "all"},
	} {
		set, err := Parse(tc.input)
		if err != nil {
			t.Errorf("Parse(%q): %v", tc.input, err)
			continue
		}
		if got := set.String(); got != tc.want {
			t.Errorf("set parsed from %q prints %q; want %q", tc.input, got, tc.want)
		}
	}
}
