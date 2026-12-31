package memory

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

const Name = "memory"

const sourcePrefix = "memory:"

const maxNameLength = 512

// Secret is one secret the memory store holds, and one entry of its file.
type Secret struct {
	// Name is the secret's full name, the prefix included.
	Name string            `json:"name"`
	Tags map[string]string `json:"tags"`
	// Value is its current value; "" is a secret with no value.
	Value string `json:"value"`
	// OffKey marks it off the agent-secrets key, which the policy refuses to serve.
	OffKey bool `json:"off_key,omitempty"`
	// CreatedAt is when it was created, unset where nobody says.
	CreatedAt *time.Time `json:"created_at,omitempty"`
	// DeletedAt, when set, is when it was scheduled for deletion: List leaves it out and Describe
	// and Read answer ErrNotFound, unless a read asks for deleted secrets.
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

type Store struct {
	mu          sync.Mutex
	secrets     map[string]Secret
	version     map[string]uint64
	serial      uint64
	path, shown string
	file        []byte
	next, held  map[string]error
	calls       map[string]int
}

func New(secrets ...Secret) *Store {
	s := &Store{secrets: map[string]Secret{}, version: map[string]uint64{}, next: map[string]error{}, held: map[string]error{}, calls: map[string]int{}}
	for _, secret := range secrets {
		s.hold(secret)
	}
	return s
}

func Source(id string) string { return sourcePrefix + id }

func (s *Store) Put(secret Secret) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hold(secret)
}

func (s *Store) Get(id string) (Secret, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	secret, ok := s.secrets[id]
	secret.Tags = maps.Clone(secret.Tags)
	return secret, ok
}

func (s *Store) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.secrets, id)
	delete(s.version, id)
}

func (s *Store) FailNext(call string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next[call] = err
}

func (s *Store) Fail(call string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		delete(s.held, call)
		return
	}
	s.held[call] = err
}

func (s *Store) Calls(call string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if call != "" {
		return s.calls[call]
	}
	total := 0
	for _, n := range s.calls {
		total += n
	}
	return total
}

func (s *Store) begin(call string) error {
	s.calls[call]++
	if err, ok := s.next[call]; ok {
		delete(s.next, call)
		return err
	}
	if err, ok := s.held[call]; ok {
		return err
	}
	return s.follow()
}

func (s *Store) hold(secret Secret) {
	held, had := s.secrets[secret.Name]
	if _, numbered := s.version[secret.Name]; !had || !numbered || held.Value != secret.Value {
		s.serial++
		s.version[secret.Name] = s.serial
	}
	s.secrets[secret.Name] = secret
}

func (s *Store) listing(id string, opts secretstore.ReadOptions) secretstore.Listing {
	secret := s.secrets[id]
	tags := maps.Clone(secret.Tags)
	if tags == nil {
		tags = map[string]string{}
	}
	ls := secretstore.Listing{ID: id, Source: Source(id), Tags: tags, HasCurrentValue: secret.Value != ""}
	ls.KeyReference = strconv.FormatBool(secret.OffKey)
	onKey := !secret.OffKey
	ls.OnKey = func(context.Context) (bool, error) { return onKey, nil }
	if ls.HasCurrentValue {
		ls.Version = "memory-" + strconv.FormatUint(s.version[id], 10)
	}
	_, labelled := tags[secretstore.CreateLabel]
	ls.Unfilled = labelled && !ls.HasCurrentValue
	if secret.CreatedAt != nil {
		ls.Created = *secret.CreatedAt
	}
	if secret.DeletedAt != nil {
		ls.Deleted = *secret.DeletedAt
	}
	if opts.Versions {
		ls.Versions = map[string][]string{}
		if ls.Version != "" {
			ls.Versions[ls.Version] = []string{"CURRENT"}
		}
	}
	return ls
}

func (s *Store) List(_ context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("list"); err != nil {
		return nil, err
	}
	var listings []secretstore.Listing
	for id, secret := range s.secrets {
		if !strings.HasPrefix(id, prefix) || secret.DeletedAt != nil && !opts.IncludeDeleted {
			continue
		}
		listings = append(listings, s.listing(id, opts))
	}
	return listings, nil
}

func (s *Store) Describe(_ context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("describe"); err != nil {
		return secretstore.Listing{}, err
	}
	secret, ok := s.secrets[id]
	if !ok || secret.DeletedAt != nil && !opts.IncludeDeleted {
		return secretstore.Listing{}, secretstore.ErrNotFound
	}
	return s.listing(id, opts), nil
}

func (s *Store) Read(_ context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("read"); err != nil {
		return "", err
	}
	id, ok := strings.CutPrefix(source, sourcePrefix)
	if !ok {
		return "", secretstore.ErrNotFound
	}
	secret, held := s.secrets[id]
	if !held || secret.DeletedAt != nil && !opts.IncludeDeleted || secret.Value == "" {
		return "", secretstore.ErrNotFound
	}
	return secret.Value, nil
}

var errNameRule = errors.New("a memory secret's name is 1 to 512 printable ASCII bytes with no space")

func (s *Store) ValidName(id string) error {
	if len(id) == 0 || len(id) > maxNameLength {
		return fmt.Errorf("under the prefix it makes a %d-byte name: %w", len(id), errNameRule)
	}
	for i := range len(id) {
		if id[i] < 0x21 || id[i] > 0x7e {
			return fmt.Errorf("under the prefix it makes a name with the byte %#x: %w", id[i], errNameRule)
		}
	}
	return nil
}

func (s *Store) ListLag() time.Duration { return 0 }
