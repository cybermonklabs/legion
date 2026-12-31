package accesswire_test

import (
	"bytes"
	"crypto/ecdsa"
	_ "embed"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/cybermonklabs/legion/packages/envoy/accesswire"
)

const wait = 2 * time.Second

//go:embed testdata/signed-example.json
var signedExample []byte

func exampleList() accesswire.List {
	return accesswire.List{
		Projects: []accesswire.Project{
			{
				Key:       "KITE",
				CreatedAt: time.Date(2026, 11, 16, 1, 57, 36, 123456000, time.UTC),
				State:     accesswire.Private,
				Revision:  7,
				Named:     []string{"ana@example.com", "ben@example.com", "kim@example.com", "olga@example.com"},
				Owner:     "olga@example.com",
				People:    []string{"ben@example.com"},
				Groups:    []string{"design"},
			},
			{
				Key:       "LARK",
				CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
				State:     accesswire.Public,
				Named:     []string{"ben@example.com", "kim@example.com"},
				Owner:     "ben@example.com",
				People:    []string{"kim@example.com"},
				Groups:    []string{},
			},
			{
				Key:       "WREN",
				CreatedAt: time.Date(2026, 12, 20, 10, 30, 0, 500000000, time.UTC),
				State:     accesswire.Preparing,
				Revision:  12,
				Named:     []string{"linus@example.com"},
				People:    []string{"linus@example.com"},
				Groups:    []string{},
			},
		},
		Groups: []accesswire.Group{
			{Name: "design", Owner: "ana@example.com", Members: []string{"ana@example.com", "kim@example.com"}},
			{Name: "unused", Owner: "ben@example.com", Members: []string{}},
		},
		Limited: []string{"kim@example.com"},
		OnHold:  []string{"linus@example.com"},
	}
}

func encode(t *testing.T, list accesswire.List) []byte {
	t.Helper()
	body, err := accesswire.Encode(list)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestAnExampleThatAnotherProgramSignedReads(t *testing.T) {
	t.Parallel()
	var example struct {
		PublicKey     jose.JSONWebKey     `json:"public_key"`
		Question      accesswire.Question `json:"question"`
		Answer        accesswire.Answer   `json:"answer"`
		AnswerUnknown accesswire.Answer   `json:"answer_unknown"`
		List          string              `json:"list"`
	}
	if err := json.Unmarshal(signedExample, &example); err != nil {
		t.Fatal(err)
	}
	public, ok := example.PublicKey.Key.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("the example's key is a %T", example.PublicKey.Key)
	}
	keys, err := accesswire.NewKeys(public)
	if err != nil {
		t.Fatal(err)
	}
	if err := keys.VerifyRecord(example.Question.Record); err != nil {
		t.Fatalf("the record of the question: %v", err)
	}
	verdict, err := keys.Judge(example.Question, example.Answer, example.Question.Record)
	if err != nil {
		t.Fatal(err)
	}
	if verdict.Outcome != accesswire.NewList || verdict.Record.Number() != 1798531260000001 || verdict.Wait != wait {
		t.Fatalf("verdict %s, number %d, wait %s", verdict.Outcome, verdict.Record.Number(), verdict.Wait)
	}
	if !reflect.DeepEqual(verdict.List, exampleList()) {
		t.Fatalf("read %+v, want %+v", verdict.List, exampleList())
	}
	if string(verdict.Body) != example.List {
		t.Fatalf("body %s, want %s", verdict.Body, example.List)
	}
	if body := encode(t, exampleList()); string(body) != example.List {
		t.Fatalf("Encode wrote %s, want %s", body, example.List)
	}
	unknown, err := keys.Judge(example.Question, example.AnswerUnknown, example.Question.Record)
	if err != nil || unknown.Outcome != accesswire.Unknown {
		t.Fatalf("the unknown answer: %s, %v", unknown.Outcome, err)
	}
}

func TestEqualListsHaveEqualBytes(t *testing.T) {
	t.Parallel()
	list := exampleList()
	list.Projects[0].CreatedAt = list.Projects[0].CreatedAt.In(time.FixedZone("behind", -8*60*60))
	list.Projects[0].Named = append(list.Projects[0].Named, "ana@example.com")
	slices.Reverse(list.Projects[0].Named)
	list.Projects[1].Groups = nil
	list.Groups[1].Members = nil
	slices.Reverse(list.Groups[0].Members)
	slices.Reverse(list.Projects)
	slices.Reverse(list.Groups)
	want, got := encode(t, exampleList()), encode(t, list)
	if !bytes.Equal(got, want) {
		t.Fatalf("the same list in another order is %s, want %s", got, want)
	}
	if empty := encode(t, accesswire.List{}); string(empty) != `{"form":1,"projects":[],"groups":[],"limited":[],"on_hold":[]}` {
		t.Fatalf("the empty list is %s", empty)
	}
}

func TestEncodeRefusesWhatNoFollowerReads(t *testing.T) {
	t.Parallel()
	unknown := exampleList()
	unknown.Projects[1].State = "archived"
	for _, row := range []struct {
		name string
		list accesswire.List
	}{
		{"an unknown state", unknown},
		{"no state", accesswire.List{Projects: []accesswire.Project{{Key: "KITE"}}}},
		{"a list above the bound", accesswire.List{Limited: []string{strings.Repeat("a", accesswire.MaxListBytes)}}},
	} {
		if _, err := accesswire.Encode(row.list); err == nil {
			t.Errorf("%s: encoded", row.name)
		}
	}
}

func TestRepeatedIdentitiesAreRefused(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	for _, row := range []struct {
		name string
		put  func(*accesswire.List)
	}{
		{"identical project", func(list *accesswire.List) {
			list.Projects = append(list.Projects, list.Projects[0])
		}},
		{"conflicting project", func(list *accesswire.List) {
			repeated := list.Projects[0]
			repeated.State = accesswire.Public
			list.Projects = append(list.Projects, repeated)
		}},
		{"reused project key", func(list *accesswire.List) {
			repeated := list.Projects[0]
			repeated.CreatedAt = repeated.CreatedAt.Add(time.Second)
			list.Projects = append(list.Projects, repeated)
		}},
		{"identical group", func(list *accesswire.List) {
			list.Groups = append(list.Groups, list.Groups[0])
		}},
		{"conflicting group", func(list *accesswire.List) {
			repeated := list.Groups[0]
			repeated.Members = []string{"max@example.com"}
			list.Groups = append(list.Groups, repeated)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			list := exampleList()
			row.put(&list)
			for _, reversed := range []bool{false, true} {
				if reversed {
					slices.Reverse(list.Projects)
					slices.Reverse(list.Groups)
				}
				if _, err := accesswire.Encode(list); err == nil {
					t.Errorf("reversed %t: encoded repeated identities", reversed)
				}
				body, err := json.Marshal(struct {
					Form int `json:"form"`
					accesswire.List
				}{Form: 1, List: list})
				if err != nil {
					t.Fatal(err)
				}
				opened, err := accesswire.Open(dispatch.record(t, 10, body), body)
				if !errors.Is(err, accesswire.ErrList) || !reflect.DeepEqual(opened, accesswire.List{}) {
					t.Errorf("reversed %t: opened %+v, %v", reversed, opened, err)
				}
			}
		})
	}
}

func TestEncodeRefusesAPersonsNameInAnotherSpelling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		put  func(*accesswire.List, string)
	}{
		{"named", func(list *accesswire.List, name string) { list.Projects[0].Named[0] = name }},
		{"the owner of a project", func(list *accesswire.List, name string) { list.Projects[0].Owner = name }},
		{"on an access list", func(list *accesswire.List, name string) { list.Projects[0].People[0] = name }},
		{"the owner of a group", func(list *accesswire.List, name string) { list.Groups[0].Owner = name }},
		{"in a group", func(list *accesswire.List, name string) { list.Groups[0].Members[0] = name }},
		{"limited", func(list *accesswire.List, name string) { list.Limited[0] = name }},
		{"on hold", func(list *accesswire.List, name string) { list.OnHold[0] = name }},
	} {
		list := exampleList()
		row.put(&list, "zoe@Example.com")
		if _, err := accesswire.Encode(list); err == nil || strings.Contains(err.Error(), "zoe") {
			t.Errorf("%s: %v", row.name, err)
		}
		row.put(&list, "zo\u00cb@example.com")
		if _, err := accesswire.Encode(list); err != nil {
			t.Errorf("%s, with a capital that is not from A to Z: %v", row.name, err)
		}
	}
}

func TestSeesIsTheRuleOfTheList(t *testing.T) {
	t.Parallel()
	list := exampleList()
	list.Projects[2].Named = append(list.Projects[2].Named, "ben@example.com")
	list.Projects = append(list.Projects, accesswire.Project{Key: "MOTH", State: accesswire.Public, Named: []string{"ben@example.com"}})
	for _, row := range []struct {
		name, person, project string
		want                  bool
	}{
		{"on hold, in a public project", "linus@example.com", "LARK", false},
		{"on hold, in a project that names them", "linus@example.com", "WREN", false},
		{"on hold in another spelling", "Linus@Example.com", "LARK", false},
		{"limited, in a public project", "kim@example.com", "MOTH", false},
		{"limited in another spelling, in a public project", "KIM@example.com", "MOTH", false},
		{"limited, in a public project that names them", "kim@example.com", "LARK", true},
		{"limited, in a private project that names them", "kim@example.com", "KITE", true},
		{"full, in a public project", "ana@example.com", "LARK", true},
		{"full, in a private project that names them", "ana@example.com", "KITE", true},
		{"full in another spelling, in a private project that names them", "ANA@EXAMPLE.COM", "KITE", true},
		{"full, in a project that turns private and names them", "ben@example.com", "WREN", true},
		{"full, in a private project that does not name them", "max@example.com", "KITE", false},
		{"full, in a project that turns private and does not name them", "ana@example.com", "WREN", false},
		{"a colleague whom the list does not have, in a public project", "max@example.com", "LARK", true},
		{"a letter that only Unicode takes for a k", "\u212aim@example.com", "KITE", false},
		{"a project that the list does not have", "ana@example.com", "NONE", false},
		{"a key in another spelling", "ana@example.com", "kite", false},
	} {
		if got := list.Sees(row.person, row.project); got != row.want {
			t.Errorf("%s: %s sees %s: %t, want %t", row.name, row.person, row.project, got, row.want)
		}
	}
	if (accesswire.List{}).Sees("ana@example.com", "KITE") {
		t.Error("somebody sees a project of the empty list")
	}
}

func TestOpenReadsOnlyTheRecordsOwnBytes(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	body := encode(t, exampleList())
	record := dispatch.record(t, 10, body)
	list, err := accesswire.Open(record, body)
	if err != nil || !reflect.DeepEqual(list, exampleList()) {
		t.Fatalf("read %+v, %v", list, err)
	}
	changed := bytes.Replace(body, []byte("kim@example.com"), []byte("tim@example.com"), 1)
	for _, row := range []struct {
		name   string
		record accesswire.Record
		body   []byte
	}{
		{"a changed byte", record, changed},
		{"no bytes", record, nil},
		{"no record", accesswire.Record{}, body},
	} {
		if list, err := accesswire.Open(row.record, row.body); !errors.Is(err, accesswire.ErrList) || !reflect.DeepEqual(list, accesswire.List{}) {
			t.Errorf("%s: read %+v, %v", row.name, list, err)
		}
	}
}

func TestOpenRefusesASignedListThatThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	for _, row := range []struct{ name, body string }{
		{"a later form", `{"form":2,"projects":[],"groups":[],"limited":[],"on_hold":[]}`},
		{"no form", `{"projects":[],"groups":[],"limited":[],"on_hold":[]}`},
		{"an unknown state", `{"form":1,"projects":[{"key":"KITE","state":"archived"}]}`},
		{"no state", `{"form":1,"projects":[{"key":"KITE"}]}`},
		{"a person on hold in another spelling", `{"form":1,"on_hold":["Linus@example.com"]}`},
		{"half a list", `{"form":1,"projects":[`},
		{"a list above the bound", string(paddedList(accesswire.MaxListBytes + 1))},
	} {
		body := []byte(row.body)
		if _, err := accesswire.Open(dispatch.record(t, 10, body), body); !errors.Is(err, accesswire.ErrList) {
			t.Errorf("%s: %v", row.name, err)
		}
	}
}
