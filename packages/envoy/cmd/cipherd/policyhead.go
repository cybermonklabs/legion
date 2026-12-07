package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/redact"
)

// policyHeadCommand is the subcommand that prints the committed policy head's identity instead
// of serving: `broker policy-head [--against <identity file>]`.
const policyHeadCommand = "policy-head"

// policyHeadAgainstFlag names the identity file policy-head compares the head with.
const policyHeadAgainstFlag = "against"

// policyHeadForm is the subcommand as a person writes it, which its usage line and the unknown
// subcommand's line name.
const policyHeadForm = policyHeadCommand + " [--" + policyHeadAgainstFlag + " <identity file>]"

// policyHeadUsage is the one line every usage error of the subcommand prints.
const policyHeadUsage = "broker: usage: broker " + policyHeadForm + ", the identity file holding the identity " +
	policyHeadCommand + " printed, and nothing else"

// headContentMembers are the members of the identity --against compares: what the head's policy
// is. revision and the validation pair are local to a database and to time, and are printed beside
// the result in the receipt, never compared.
var headContentMembers = []string{"snapshot_digest", "profile_generation", "profile_file_digest", "configuration_digest", "descriptor_version"}

// policyHeadReceipt is the line --against prints for exit 0 and exit 1, serialized RFC 8785
// (policy.CanonicalJSON), so its members are written in key order whatever their order here.
// Reference is the --against file's text, every byte of it; Head is the database's identity.
type policyHeadReceipt struct {
	Comparison string              `json:"comparison"`
	Result     string              `json:"result"`
	Differs    []string            `json:"differs"`
	Reference  string              `json:"reference"`
	Head       policy.HeadIdentity `json:"head"`
}

// runPolicyHead runs `policy-head`: it reads the committed policy head and its revision in one
// read-only transaction and prints the head's identity (policy.HeadIdentity) on one RFC 8785
// line. It signs in as the broker signs in to its database, through config.LoadDatabase and
// BROKER_DATABASE_URL, the one setting it reads, and openStore, as revoke-dispatch-signins does;
// it binds no listener and migrates nothing.
//
// With --against it first reads the identity file, before any database read, and holds it to
// the object it prints (policy.ParseHeadIdentity). It compares the content members
// (headContentMembers), each as its RFC 8785 value, and prints one receipt line
// (policyHeadReceipt): comparison full, result equal or differs, differs the sorted names of the
// content members that differ, reference the file's text, and head the database's identity. It
// exits 0 when they are equal and 1 naming each one that differs; exit 1 means only that.
//
// A usage error, a BROKER_DATABASE_URL that config.LoadDatabase refuses, in its words, which quote
// no URL, and an identity file that is not the identity exit 2 before any connection. A database
// error, or a database with no head, exits 3 (exitUnknown), saying which and naming the database
// as BROKER_DATABASE_URL and the URL as redact.URL prints it. Neither exit prints an identity or a
// receipt.
func runPolicyHead(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+policyHeadCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, policyHeadUsage) }
	against := flags.String(policyHeadAgainstFlag, "", "the identity file: the line "+policyHeadCommand+" printed for the head to compare with")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	compared := false
	flags.Visit(func(f *flag.Flag) { compared = compared || f.Name == policyHeadAgainstFlag })
	path := strings.TrimSpace(*against)
	if flags.NArg() != 0 || compared && path == "" {
		flags.Usage()
		return 2
	}
	var reference []byte
	var referenceIdentity policy.HeadIdentity
	if compared {
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(stderr, "%s: --%s %s cannot be read: %s\n", policyHeadCommand, policyHeadAgainstFlag, path, fileerr.Class(err))
			return 2
		}
		if referenceIdentity, err = policy.ParseHeadIdentity(data); err != nil {
			fmt.Fprintf(stderr, "%s: --%s %s %v: it is not the identity %s prints\n", policyHeadCommand, policyHeadAgainstFlag, path, err, policyHeadCommand)
			return 2
		}
		reference = data
	}
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyHeadCommand, err)
		return 2
	}
	database := "BROKER_DATABASE_URL " + redact.URL(cfg.DatabaseURL)
	head, err := readCommittedHead(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", policyHeadCommand, database, err)
		return exitUnknown
	}
	if head.Revision == 0 {
		fmt.Fprintf(stderr, "%s: %s: the database holds no policy head: no broker has committed a complete policy load to it\n", policyHeadCommand, database)
		return exitUnknown
	}
	identity := policy.NewHeadIdentity(head)
	if !compared {
		line, err := identity.Canonical()
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", policyHeadCommand, err)
			return exitUnknown
		}
		fmt.Fprintf(stdout, "%s\n", line)
		return 0
	}
	was, err := identityMembers(referenceIdentity)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyHeadCommand, err)
		return exitUnknown
	}
	is, err := identityMembers(identity)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyHeadCommand, err)
		return exitUnknown
	}
	differs := []string{}
	for _, member := range headContentMembers {
		if !bytes.Equal(was[member], is[member]) {
			differs = append(differs, member)
		}
	}
	slices.Sort(differs)
	receipt := policyHeadReceipt{Comparison: "full", Result: "equal", Differs: differs, Reference: string(reference), Head: identity}
	if len(differs) > 0 {
		receipt.Result = "differs"
	}
	line, err := policy.CanonicalJSON(receipt)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyHeadCommand, err)
		return exitUnknown
	}
	fmt.Fprintf(stdout, "%s\n", line)
	if len(differs) == 0 {
		return 0
	}
	for _, member := range differs {
		fmt.Fprintf(stderr, "%s: %s differs: %s in --%s %s, %s at the head\n", policyHeadCommand, member, was[member], policyHeadAgainstFlag, path, is[member])
	}
	return 1
}

// readCommittedHead opens the database cfg names as the broker does (openStore) and reads the
// head's identity and its revision in one read-only transaction (store.ReadPolicyIdentity), which
// can neither write nor refresh the validation pair: a head with no revision answers Revision zero.
func readCommittedHead(ctx context.Context, cfg config.Config) (policyrev.Head, error) {
	st, err := openStore(ctx, cfg)
	if err != nil {
		return policyrev.Head{}, err
	}
	defer st.Close()
	var head policyrev.Head
	err = pgx.BeginTxFunc(ctx, st.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		head, err = store.ReadPolicyIdentity(ctx, tx)
		return err
	})
	if err != nil {
		return policyrev.Head{}, fmt.Errorf("read the policy head: %w", err)
	}
	return head, nil
}

// identityMembers is each member of identity by name, its value as its RFC 8785 JSON.
func identityMembers(identity policy.HeadIdentity) (map[string]jsontext.Value, error) {
	data, err := identity.Canonical()
	if err != nil {
		return nil, err
	}
	var members map[string]jsontext.Value
	if err := jsonv2.Unmarshal(data, &members); err != nil {
		return nil, errors.New("the canonical identity is not one JSON object")
	}
	return members, nil
}
