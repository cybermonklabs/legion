// Package accesswire holds the form of Dispatch's list of who may see which project, of the
// question by which a service that follows the list asks for it, and of the answer, with their
// signatures and the checks that a follower makes.
//
// One document serves both uses: the bytes that a follower gets are those that Dispatch keeps
// outside its database (Encode). Their number is not in them. A Record signs it with their hash,
// so a new number for the same list changes neither the bytes nor the hash, and a follower's
// record can be compared with the list outside.
//
// List.Sees is the one rule by which a follower reads the list. Each person's name in it is the
// email by which they sign in, with A to Z in lower case and every other letter as it is. A
// project's key and the time at which it was made say together which project it is, since a key
// can name another project after a restore.
//
// The package knows no clock, no database and no route, and does not compare two lists: what a
// lost project ends is for each follower to say. It imports the standard library and go-jose
// alone.
package accesswire

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

const (
	// MaxListBytes is the most that a list's bytes take. Encode writes no longer list, Open reads
	// none, and Judge stops there when it unpacks an answer's.
	MaxListBytes = 32 << 20
	// MaxPackedListBytes is the most that they take under gzip. Signer.Answer sends no longer list,
	// and Judge refuses one before it unpacks any of it. In JSON they take a third more, for which
	// a reader bounds the body that it takes.
	MaxPackedListBytes = 8 << 20
)

const (
	form       = 1
	hashPrefix = "sha256:"
)

// ErrList says that a list is not the one whose hash is signed, or that this build cannot read it.
var ErrList = errors.New("access list: not the signed list, or not one that this build reads")

// ProjectState says who sees a project beside the people whom it names.
type ProjectState string

const (
	// Public is a project that each full member sees.
	Public ProjectState = "public"
	// Preparing is a project on its way to Private, which a follower treats as private already.
	Preparing ProjectState = "preparing"
	// Private is a project that only the people whom it names see.
	Private ProjectState = "private"
)

// List says who may see which project. Groups holds every group, also one that is on no access
// list, for the copy outside Dispatch's database; a follower needs only Projects, Limited and
// OnHold.
type List struct {
	Projects []Project `json:"projects"`
	Groups   []Group   `json:"groups"`
	Limited  []string  `json:"limited"`
	OnHold   []string  `json:"on_hold"`
}

// Project is one project. Named holds everybody whom its owner, its access list and the groups on
// that list name, and is what a follower reads. Owner, People and Groups are the parts from which
// it is made, for the copy outside Dispatch's database. Owner is empty where the project has none.
// Revision is that of its newest switch to private, 0 where it had none.
type Project struct {
	Key       string       `json:"key"`
	CreatedAt time.Time    `json:"created_at"`
	State     ProjectState `json:"state"`
	Revision  int64        `json:"revision"`
	Named     []string     `json:"named"`
	Owner     string       `json:"owner,omitempty"`
	People    []string     `json:"people"`
	Groups    []string     `json:"groups"`
}

// Group is one group with everybody in it.
type Group struct {
	Name    string   `json:"name"`
	Owner   string   `json:"owner"`
	Members []string `json:"members"`
}

// Sees reports whether person may see the project whose key is project. A person on hold sees
// nothing. Anybody else sees each project that names them, and, unless they are limited, each
// Public one. A project that the list does not have is seen by nobody.
//
// The list names the people whom something limits or lets in, and not everybody who works here: a
// name that it does not have counts as a full member. So the caller has to know from somewhere
// else that person is a colleague. A to Z in person count as their lower case, so no other
// spelling of a name gets around a hold or a limit.
func (l List) Sees(person, project string) bool {
	person = fold(person)
	if slices.Contains(l.OnHold, person) {
		return false
	}
	for _, one := range l.Projects {
		if one.Key == project {
			return slices.Contains(one.Named, person) || one.State == Public && !slices.Contains(l.Limited, person)
		}
	}
	return false
}

type listBody struct {
	Form int `json:"form"`
	List
}

// Encode writes the bytes of a list: projects and groups by name, each name once and in order, so
// two lists that say the same have the same bytes. It refuses a repeated project key or group
// name, a project whose state it does not know, a person's name with a capital from A to Z in it,
// and a list above MaxListBytes. Its errors name no project and no person.
func Encode(list List) ([]byte, error) {
	if err := list.check(); err != nil {
		return nil, fmt.Errorf("access list: %w", err)
	}
	projects := append([]Project{}, list.Projects...)
	slices.SortFunc(projects, func(a, b Project) int { return strings.Compare(a.Key, b.Key) })
	for i := range projects {
		project := &projects[i]
		project.CreatedAt = project.CreatedAt.UTC()
		project.Named = inOrder(project.Named)
		project.People = inOrder(project.People)
		project.Groups = inOrder(project.Groups)
	}
	groups := append([]Group{}, list.Groups...)
	slices.SortFunc(groups, func(a, b Group) int { return strings.Compare(a.Name, b.Name) })
	for i := range groups {
		groups[i].Members = inOrder(groups[i].Members)
	}
	body, err := json.Marshal(listBody{Form: form, List: List{
		Projects: projects,
		Groups:   groups,
		Limited:  inOrder(list.Limited),
		OnHold:   inOrder(list.OnHold),
	}})
	if err != nil {
		return nil, fmt.Errorf("access list: %w", err)
	}
	if len(body) > MaxListBytes {
		return nil, fmt.Errorf("access list: %d bytes, more than %d", len(body), MaxListBytes)
	}
	return body, nil
}

// Hash is the hash that a Record signs for a list's bytes: sha256: and their SHA-256 in hex.
func Hash(body []byte) string {
	sum := sha256.Sum256(body)
	return hashPrefix + hex.EncodeToString(sum[:])
}

// Open reads the bytes of the list that record names. It answers ErrList where they are not that
// list, or where Encode would refuse their identities, length, form, state or person spelling.
// A follower reads the list that it has stored through it. It does not check record's signature:
// Keys.VerifyRecord does.
func Open(record Record, body []byte) (List, error) {
	if len(body) > MaxListBytes {
		return List{}, fmt.Errorf("%w: more than %d bytes", ErrList, MaxListBytes)
	}
	if Hash(body) != record.hash {
		return List{}, fmt.Errorf("%w: another hash", ErrList)
	}
	var read listBody
	if err := json.Unmarshal(body, &read); err != nil {
		return List{}, fmt.Errorf("%w: %v", ErrList, err)
	}
	if read.Form != form {
		return List{}, fmt.Errorf("%w: form %d", ErrList, read.Form)
	}
	if err := read.check(); err != nil {
		return List{}, fmt.Errorf("%w: %v", ErrList, err)
	}
	return read.List, nil
}

func (l List) check() error {
	people := slices.Concat(l.Limited, l.OnHold)
	projects := make(map[string]bool, len(l.Projects))
	for _, project := range l.Projects {
		if projects[project.Key] {
			return errors.New("a project key appears more than once")
		}
		projects[project.Key] = true
		switch project.State {
		case Public, Preparing, Private:
		default:
			return fmt.Errorf("a project has the state %q", project.State)
		}
		people = append(people, project.Owner)
		people = append(people, project.Named...)
		people = append(people, project.People...)
	}
	groups := make(map[string]bool, len(l.Groups))
	for _, group := range l.Groups {
		if groups[group.Name] {
			return errors.New("a group name appears more than once")
		}
		groups[group.Name] = true
		people = append(people, group.Owner)
		people = append(people, group.Members...)
	}
	if slices.ContainsFunc(people, func(name string) bool { return fold(name) != name }) {
		return errors.New("a person's name has a capital from A to Z")
	}
	return nil
}

func fold(name string) string {
	folded := []byte(name)
	for i, b := range folded {
		if 'A' <= b && b <= 'Z' {
			folded[i] = b + 'a' - 'A'
		}
	}
	return string(folded)
}

func inOrder(names []string) []string {
	ordered := append([]string{}, names...)
	slices.Sort(ordered)
	return slices.Compact(ordered)
}

func pack(body []byte) ([]byte, error) {
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	if _, err := writer.Write(body); err != nil {
		return nil, fmt.Errorf("access list: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("access list: %w", err)
	}
	if packed.Len() > MaxPackedListBytes {
		return nil, fmt.Errorf("access list: %d bytes under gzip, more than %d", packed.Len(), MaxPackedListBytes)
	}
	return packed.Bytes(), nil
}

func unpack(packed []byte) ([]byte, error) {
	if len(packed) > MaxPackedListBytes {
		return nil, fmt.Errorf("%w: %d bytes under gzip, more than %d", ErrList, len(packed), MaxPackedListBytes)
	}
	source := bytes.NewReader(packed)
	reader, err := gzip.NewReader(source)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrList, err)
	}
	reader.Multistream(false)
	body, err := io.ReadAll(io.LimitReader(reader, MaxListBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrList, err)
	}
	if len(body) > MaxListBytes {
		return nil, fmt.Errorf("%w: more than %d bytes", ErrList, MaxListBytes)
	}
	if source.Len() != 0 {
		return nil, fmt.Errorf("%w: %d bytes stand after it", ErrList, source.Len())
	}
	return body, nil
}
