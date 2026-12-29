package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/fileerr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policyrev"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const policyHeadCommand = "policy-head"

const policyHeadAgainstFlag = "against"

const policyHeadForm = policyHeadCommand + " [--" + policyHeadAgainstFlag + " <identity file>]"

const policyHeadUsage = "broker: usage: broker " + policyHeadForm + ", the identity file holding the identity " +
	policyHeadCommand + " printed, and nothing else"

var headContentMembers = []string{"snapshot_digest", "profile_generation", "profile_file_digest", "configuration_digest", "descriptor_version"}

type policyHeadReceipt struct {
	Comparison string              `json:"comparison"`
	Result     string              `json:"result"`
	Differs    []string            `json:"differs"`
	Reference  string              `json:"reference"`
	Head       policy.HeadIdentity `json:"head"`
}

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
	was, err := policy.CanonicalMembers(referenceIdentity)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyHeadCommand, err)
		return exitUnknown
	}
	is, err := policy.CanonicalMembers(identity)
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
