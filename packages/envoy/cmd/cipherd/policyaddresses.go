package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/redact"
)

// policyAddressesCommand is the subcommand that prints the addresses a commit of a higher profile
// generation waits at, each with its live processes, and with --retire takes one off that list:
// `broker policy-addresses [--retire <address> [--force]]`.
const policyAddressesCommand = "policy-addresses"

// policyAddressesRetireFlag names the address policy-addresses takes off the list, and
// policyAddressesForceFlag retires it even while a process there is live.
const (
	policyAddressesRetireFlag = "retire"
	policyAddressesForceFlag  = "force"
)

// policyAddressesForm is the subcommand as a person writes it.
const policyAddressesForm = policyAddressesCommand + " [--" + policyAddressesRetireFlag + " <address> [--" + policyAddressesForceFlag + "]]"

// policyAddressesUsage is the one line every usage error of the subcommand prints.
const policyAddressesUsage = "broker: usage: broker " + policyAddressesForm + ", the address as " + policyAddressesCommand + " prints it"

// runPolicyAddresses runs `policy-addresses`. Every address a broker process has served the
// database at stays in policy_addresses until it is retired, and a commit of a higher profile
// generation waits until each one has a live process ready to serve it
// (store.CommitPolicyRevision); an address whose deployment is gone for good would hold every such
// commit back, and this is how it is taken off.
//
// With no flag it prints one line per address, in order: the address, then live=<n>, the number
// of its processes whose row is live, and then one line, indented by two spaces, per such process:
// its id, generation, profile_file, configuration, snapshot and serving. With --retire <address>
// it deletes that address and its rows (store.RetirePolicyAddress), prints `retired <address>` and
// exits 0; it exits 1 saying there is no such address, or, without --force, that the address still
// has live processes, which record it again at their next beat and would be left behind by a
// commit in between. It signs in as the broker does (config.LoadDatabase, openStore), reads no
// other setting, binds no listener and migrates nothing. A usage error and a BROKER_DATABASE_URL
// that config.LoadDatabase refuses exit 2; a database error exits 3 (exitUnknown), naming the URL
// only as redact.URL prints it.
func runPolicyAddresses(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+policyAddressesCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, policyAddressesUsage) }
	retire := flags.String(policyAddressesRetireFlag, "", "the address to take off the list, as "+policyAddressesCommand+" prints it")
	force := flags.Bool(policyAddressesForceFlag, false, "retire the address even while a process there is live")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	retiring := false
	flags.Visit(func(f *flag.Flag) { retiring = retiring || f.Name == policyAddressesRetireFlag })
	address := strings.TrimSpace(*retire)
	if flags.NArg() != 0 || retiring && address == "" || *force && !retiring {
		flags.Usage()
		return 2
	}
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyAddressesCommand, err)
		return 2
	}
	database := "BROKER_DATABASE_URL " + redact.URL(cfg.DatabaseURL)
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", policyAddressesCommand, database, err)
		return exitUnknown
	}
	defer st.Close()
	if retiring {
		retired, live, err := st.RetirePolicyAddress(ctx, address, *force)
		switch {
		case err != nil:
			fmt.Fprintf(stderr, "%s: %s: retire %s: %v\n", policyAddressesCommand, database, address, err)
			return exitUnknown
		case !retired && live > 0:
			fmt.Fprintf(stderr, "%s: %s has %d live processes, which record it again at their next beat; stop them first, or retire it with --%s\n",
				policyAddressesCommand, address, live, policyAddressesForceFlag)
			return 1
		case !retired:
			fmt.Fprintf(stderr, "%s: %s holds no address %s\n", policyAddressesCommand, database, address)
			return 1
		}
		fmt.Fprintf(stdout, "retired %s\n", address)
		return 0
	}
	addresses, err := st.PolicyAddresses(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: read the addresses: %v\n", policyAddressesCommand, database, err)
		return exitUnknown
	}
	for _, a := range addresses {
		fmt.Fprintf(stdout, "%s live=%d\n", a.Serves, len(a.Processes))
		for _, p := range a.Processes {
			fmt.Fprintf(stdout, "  %s generation=%d profile_file=%s configuration=%s snapshot=%s serving=%t\n",
				p.Process, p.ProfileGeneration, p.ProfileFileDigest, p.ConfigurationDigest, p.SnapshotDigest, p.Serving)
		}
	}
	return 0
}
