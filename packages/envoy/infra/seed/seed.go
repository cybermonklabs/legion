package seed

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

type Store interface {
	Label() string
	Describe(ctx context.Context, name string) (Description, error)
	Versions(ctx context.Context, name string) (int, error)
	Put(ctx context.Context, name string, value []byte) (version string, err error)
	Current(ctx context.Context, name string) (version string, value []byte, err error)
}

type Version struct{ ID, State string }

type Description struct {
	Exists, ScheduledForDeletion bool
	DeletionDate                 string
	Default                      *Version
}

type Unserved struct {
	Version Version
	Err     error
}

func (e *Unserved) Error() string { return e.Err.Error() }
func (e *Unserved) Unwrap() error { return e.Err }

var ErrRefused = errors.New("seed: refused")

var ErrMismatch = errors.New("seed: the stored value does not derive the public key")

var ErrNotServed = errors.New("seed: the store serves no version")

type notServed struct{ error }

func (notServed) Is(target error) bool { return target == ErrNotServed }

// ErrOvertaken is a Put that added its value and is not the secret's first version, since another
// run added one between this run's look for it and its add.
var ErrOvertaken = errors.New("seed: another run added the secret's first version before this one")

type overtaken struct{ error }

func (overtaken) Is(target error) bool { return target == ErrOvertaken }

// ErrNotAdmitted is a call that the store's access rules refused, or one never sent because the
// platform gave this process no access token: what an identity reads until its new grant applies.
var ErrNotAdmitted = errors.New("seed: the store does not admit this identity")

type notAdmitted struct{ error }

func (notAdmitted) Is(target error) bool { return target == ErrNotAdmitted }

// Annotations are a secret's annotations as one read answered them, with that read's etag.
type Annotations struct {
	Values map[string]string
	ETag   string
}

// AnnotatedStore is a Store whose secrets carry annotations, which an identity reads with no right
// to read a version's value.
type AnnotatedStore interface {
	Store
	// HoldsFirst reports whether the secret has a version 1, in any state. Secret Manager answers it
	// at once, where Current can answer ErrNotServed for hours after a version was added
	// (https://docs.cloud.google.com/secret-manager/docs/reference/consistency).
	HoldsFirst(ctx context.Context, name string) (bool, error)
	// Annotations reads the secret's annotations, or answers ErrNotAdmitted.
	Annotations(ctx context.Context, name string) (Annotations, error)
	// SetAnnotations replaces every annotation of the secret with a.Values, and is refused when the
	// secret changed since the read that answered a.ETag.
	SetAnnotations(ctx context.Context, name string, a Annotations) error
}

var readBackWaits = []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}

type refusal struct{ msg string }

func (r *refusal) Error() string        { return r.msg }
func (r *refusal) Is(target error) bool { return target == ErrRefused }

func refuse(format string, args ...any) error {
	return &refusal{msg: fmt.Sprintf(format, args...)}
}

type afterWrite struct{ msg string }

func (e *afterWrite) Error() string { return e.msg }

func afterWritef(format string, args ...any) error {
	return &afterWrite{msg: fmt.Sprintf(format, args...)}
}

func seededName(name string) error {
	if bus.HoldsSeed(name) {
		return refuse("the secret's name holds an nkey seed, which is never a secret's name (not echoed)")
	}
	return nil
}

func Check(ctx context.Context, s Store, name string) (string, error) {
	if err := seededName(name); err != nil {
		return "", err
	}
	d, err := s.Describe(ctx, name)
	if err != nil {
		return "", refuse("%v", err)
	}
	switch {
	case !d.Exists:
		return name + ": absent", nil
	case d.ScheduledForDeletion:
		return fmt.Sprintf("%s: present, scheduled for deletion (%s)", name, d.DeletionDate), nil
	}
	return defaultLine(name, s.Label(), d.Default), nil
}

func defaultLine(name, label string, v *Version) string {
	switch {
	case v == nil:
		return fmt.Sprintf("%s: present; %s: no", name, label)
	case v.State != "":
		return fmt.Sprintf("%s: present; %s: version %s is %s", name, label, v.ID, v.State)
	}
	return fmt.Sprintf("%s: present; %s: yes (version %s)", name, label, v.ID)
}

func existing(d Description, name string) error {
	if !d.Exists {
		return refuse("%s does not exist. The consumer declares it, with no value; apply that declaration first", name)
	}
	if d.ScheduledForDeletion {
		return refuse("%s is scheduled for deletion (%s); nothing is written to it", name, d.DeletionDate)
	}
	return nil
}

func pythonDate(t time.Time, loc *time.Location) string {
	t = t.In(loc)
	text := t.Format("2006-01-02 15:04:05")
	if micro := t.Nanosecond() / 1000; micro != 0 {
		text += fmt.Sprintf(".%06d", micro)
	}
	return text + t.Format("-07:00")
}

func Generate(ctx context.Context, s Store, name string, announce func(publicKey string) error) (publicKey, version string, err error) {
	if err := seededName(name); err != nil {
		return "", "", err
	}
	d, err := s.Describe(ctx, name)
	if err != nil {
		return "", "", refuse("%v", err)
	}
	if err := existing(d, name); err != nil {
		return "", "", err
	}
	if v := d.Default; v != nil {
		what := fmt.Sprintf("serves version %s by default (%s)", v.ID, s.Label())
		if v.State != "" {
			what = fmt.Sprintf("holds version %s, which %s names though it is %s", v.ID, s.Label(), v.State)
		}
		return "", "", refuse("%s already %s. generate writes only a secret's first version, so it never replaces a "+
			"seed a client may already read; use check or verify", name, what)
	}
	held, err := s.Versions(ctx, name)
	if err != nil {
		return "", "", refuse("%v", err)
	}
	if held > 0 {
		return "", "", refuse("%s already holds %d version(s). generate writes only a secret's first version, so it "+
			"never replaces a seed a client may already read; use check or verify", name, held)
	}
	user, err := nkeys.CreateUser()
	if err != nil {
		return "", "", refuse("make an nkey user for %s: %v", name, err)
	}
	defer user.Wipe()
	value, err := user.Seed()
	if err != nil {
		return "", "", refuse("read the seed of the nkey user made for %s: %v", name, err)
	}
	publicKey, err = user.PublicKey()
	if err != nil {
		return "", "", refuse("read the public key of the nkey user made for %s: %v", name, err)
	}

	if err := announce(publicKey); err != nil {
		return "", "", refuse("%s: could not print the public key: %v; nothing was written", name, err)
	}
	version, err = s.Put(ctx, name, value)
	if errors.Is(err, ErrRefused) {
		return publicKey, "", refuse("%v; nothing was written, and the public key above is not stored", err)
	}
	if err != nil {
		if version == "" {
			return publicKey, "", afterWritef("%v; whether a version was written is unknown, run check", err)
		}
		return publicKey, version, afterWritef("%v", err)
	}
	read, stored, err := readBack(ctx, s, name, version)
	if err != nil {
		return publicKey, version, err
	}
	defer clear(stored)
	if read != version {
		return publicKey, version, afterWritef("version %s was written, but %s serves version %s by default: another "+
			"writer raced this one. Run verify with the public key above before committing it", version, name, read)
	}
	derived, err := core.UserSeedPublicKey(stored)
	if err != nil {
		return publicKey, version, afterWritef("version %s was written, but it reads back as no user seed: %v", version, err)
	}
	if derived != publicKey {
		return publicKey, version, afterWritef("version %s was written, but it does not derive the public key above", version)
	}
	return publicKey, version, nil
}

func readBack(ctx context.Context, s Store, name, version string) (read string, stored []byte, err error) {
	for attempt := 0; ; attempt++ {
		held, err := s.Versions(ctx, name)
		if err != nil {
			return "", nil, afterWritef("version %s was written, but listing versions afterwards failed: %v", version, err)
		}
		if held > 1 {
			return "", nil, afterWritef("%s now holds %d version(s), not only version %s: another writer raced "+
				"this one. Run verify with the public key above before committing it", name, held, version)
		}
		if held == 1 {
			read, stored, err = s.Current(ctx, name)
			if err == nil {
				return read, stored, nil
			}
			if !errors.Is(err, ErrNotServed) {
				return "", nil, afterWritef("version %s was written, but reading it back failed: %v", version, err)
			}
		}
		if attempt == len(readBackWaits) {
			var waited time.Duration
			for _, wait := range readBackWaits {
				waited += wait
			}
			return "", nil, afterWritef("version %s was written, but %s did not show it within %s: the store has not "+
				"caught up. Run check, then verify with the public key above", version, name, waited)
		}
		select {
		case <-ctx.Done():
			return "", nil, afterWritef("version %s was written, but looking for it again was stopped (%v). Run check, "+
				"then verify with the public key above", version, ctx.Err())
		case <-time.After(readBackWaits[attempt]):
		}
	}
}

func Verify(ctx context.Context, s Store, name, publicKey string) (string, error) {
	if err := seededName(name); err != nil {
		return "", err
	}
	if !core.IsUserPublicKey(publicKey) {
		return "", refuse("%s: --public-key is not an nkey user public key (U and 55 base32 characters with a valid checksum)", name)
	}
	d, err := s.Describe(ctx, name)
	if err != nil {
		return "", refuse("%v", err)
	}
	if err := existing(d, name); err != nil {
		return "", err
	}
	label := s.Label()
	switch {
	case d.Default == nil:
		return "", refuse("%s has no %s version; nothing to verify", name, label)
	case d.Default.State != "":
		return defaultLine(name, label, d.Default), ErrMismatch
	}
	version, stored, err := s.Current(ctx, name)
	if err != nil {
		var unserved *Unserved
		if errors.As(err, &unserved) {
			return defaultLine(name, label, &unserved.Version), ErrMismatch
		}
		return "", refuse("%v", err)
	}
	defer clear(stored)
	derived, err := core.UserSeedPublicKey(stored)
	if err != nil {
		return fmt.Sprintf("%s %s (version %s) is not an nkey user seed: %v", name, label, version, err), ErrMismatch
	}
	if derived != publicKey {
		return fmt.Sprintf("%s %s (version %s) derives %s: no", name, label, version, publicKey), ErrMismatch
	}
	return fmt.Sprintf("%s %s (version %s) derives %s: yes", name, label, version, publicKey), nil
}

type StoreType struct {
	Open      func(ctx context.Context, region, account string) (Store, error)
	CheckName func(name string) error
	Help      string
}

type Stores map[string]StoreType

type mode func(ctx context.Context, s Store, name, publicKey string, stdout io.Writer) error

var modes = map[string]mode{
	"check": func(ctx context.Context, s Store, name, _ string, stdout io.Writer) error {
		line, err := Check(ctx, s, name)
		if err != nil {
			return err
		}
		return printResult(stdout, name, line, nil)
	},
	"generate": generateMode,
	"verify": func(ctx context.Context, s Store, name, publicKey string, stdout io.Writer) error {
		line, err := Verify(ctx, s, name, publicKey)
		if line == "" {
			return err
		}
		return printResult(stdout, name, line, err)
	},
}

func printResult(stdout io.Writer, name, line string, err error) error {
	if _, printErr := fmt.Fprintln(stdout, line); printErr != nil {
		return refuse("%s: could not print the result: %v", name, printErr)
	}
	return err
}

func generateMode(ctx context.Context, s Store, name, _ string, stdout io.Writer) error {
	announced := false
	_, version, err := Generate(ctx, s, name, func(publicKey string) error {
		if _, printErr := fmt.Fprintf(stdout, "public key: %s\n", publicKey); printErr != nil {
			return printErr
		}
		announced = true
		return nil
	})
	if !announced || errors.Is(err, ErrRefused) {
		return err
	}
	if version == "" {
		version = "unknown"
	}
	if _, printErr := fmt.Fprintf(stdout, "version id: %s\n", version); printErr != nil {
		if err != nil {
			return afterWritef("%v; and printing the version id failed: %v", err, printErr)
		}
		return afterWritef("version %s was written, but printing its version id failed: %v", version, printErr)
	}
	return err
}

const usageText = `usage: envoy-infra seed {check|generate|verify} --store <store> --name <secret> [--region <r>] [--expect-account <id>] [--public-key U…]

  check     whether the secret exists and which version its store serves by default
  generate  make an nkey user, write its seed as the secret's first version, and print its
            public key and the version id
  verify    whether the seed the store serves by default derives --public-key

The seed is never an argument, an output or a log line. Exit codes: 0 done (verify: the seed
derives the key); 1 verify found another key, no seed or a default version its store does not
serve, or generate failed after its write, so check the secret before anything else; 2 refused
before any write, or a usage error.

`

func Command(ctx context.Context, args []string, stdout, stderr io.Writer, stores Stores) int {
	names := slices.Sorted(maps.Keys(stores))

	fs := flag.NewFlagSet("envoy-infra seed", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	var store, name, region, account, publicKey string
	fs.StringVar(&store, "store", "", "the secret store: "+strings.Join(names, ", "))
	fs.StringVar(&name, "name", "", "the secret, named as its store names it (below)")
	fs.StringVar(&region, "region", "", "the store's region, for a store that has regions (below)")
	fs.StringVar(&account, "expect-account", "", "refuse, before any other call, unless the credentials are this account's, "+
		"for a store that has accounts (below)")
	fs.StringVar(&publicKey, "public-key", "", "verify only: the U… public key the stored seed must derive")
	printUsage := func() {
		_, _ = fmt.Fprint(stderr, usageText)
		fs.SetOutput(stderr)
		fs.PrintDefaults()
		fs.SetOutput(io.Discard)
		_, _ = fmt.Fprintln(stderr, "\nStores:")
		for _, n := range names {
			_, _ = fmt.Fprintf(stderr, "  %s\n    \t%s\n", n, stores[n].Help)
		}
	}
	usage := func(problem string) int {
		_, _ = fmt.Fprintf(stderr, "envoy-infra seed: %s\n", problem)
		printUsage()
		return 2
	}

	if len(args) == 0 {
		return usage("a mode is required")
	}
	mode := args[0]
	if mode == "-h" || mode == "-help" || mode == "--help" {
		printUsage()
		return 0
	}
	run, ok := modes[mode]
	if !ok {
		return usage("the mode is check, generate or verify")
	}
	if err := fs.Parse(args[1:]); err != nil {
		switch {
		case errors.Is(err, flag.ErrHelp):
			printUsage()
			return 0
		case strings.HasPrefix(err.Error(), "flag needs an argument: -"):
			return usage(err.Error())
		}
		return usage("a flag this command does not take, or a malformed one (not echoed: a seed may have been pasted there)")
	}
	given := map[string]bool{}
	var seeded []string
	fs.Visit(func(f *flag.Flag) {
		given[f.Name] = true
		if bus.HoldsSeed(f.Value.String()) {
			seeded = append(seeded, "--"+f.Name)
		}
	})
	switch {
	case len(seeded) > 0:
		return usage(strings.Join(seeded, ", ") + ": an nkey seed, which is never an argument (not echoed)")
	case fs.NArg() > 0:
		return usage("unexpected arguments after the flags")
	case store == "":
		return usage("--store is required")
	case stores[store].Open == nil:
		return usage("--store is one of: " + strings.Join(names, ", "))
	case name == "":
		return usage("--name is required")
	case mode == "verify" && !given["public-key"]:
		return usage("--public-key is required by verify")
	case mode != "verify" && given["public-key"]:
		return usage("--public-key is accepted by verify only")
	case given["expect-account"] && account == "":
		return usage("--expect-account is given empty; it is a 12-digit AWS account id, or leave the flag out")
	}
	if mode == "generate" && nullDevice(stdout) {
		return exitCode(stderr, refuse("%s: stdout is the null device, where the public key would be lost (a closed stdout "+
			"is one too: Go opens it on %s); send stdout somewhere you can read. Nothing was written", name, os.DevNull))
	}
	if check := stores[store].CheckName; check != nil {
		if err := check(name); err != nil {
			return exitCode(stderr, refuse("%v", err))
		}
	}

	s, err := stores[store].Open(ctx, region, account)
	if err != nil {
		return exitCode(stderr, refuse("%s: %v", name, err))
	}
	return exitCode(stderr, run(ctx, s, name, publicKey, stdout))
}

func nullDevice(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	got, err := f.Stat()
	if err != nil {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(got, null)
}

func exitCode(stderr io.Writer, err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrMismatch):
		return 1
	case errors.Is(err, ErrRefused):
		_, _ = fmt.Fprintf(stderr, "refused: %v\n", err)
		return 2
	}
	_, _ = fmt.Fprintf(stderr, "error after writing: %v\n", err)
	return 1
}
