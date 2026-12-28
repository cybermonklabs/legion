package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const policyAddressesCommand = "policy-addresses"

const (
	policyAddressesRetireFlag = "retire"
	policyAddressesForceFlag  = "force"
)

const policyAddressesForm = policyAddressesCommand + " [--" + policyAddressesRetireFlag + " <address> [--" + policyAddressesForceFlag + "]]"

const policyAddressesUsage = "broker: usage: broker " + policyAddressesForm + ", the address as " + policyAddressesCommand + " prints it"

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
