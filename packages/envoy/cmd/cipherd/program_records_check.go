package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	programRecordsCommand      = "program-records"
	programRecordsCheckCommand = "check"
	programRecordsCheckName    = programRecordsCommand + " " + programRecordsCheckCommand

	natsServicesFlag = "nats-services"
	newGrantFlag     = "new-grant"
	oldGrantFlag     = "old-grant"
)

const programRecordsCheckForm = programRecordsCheckName + " <file> --" + natsServicesFlag + " '<entries>' [--" + newGrantFlag + " <dispatch-grant.json> --" + oldGrantFlag + " <dispatch-grant.json of the release before>]"

const programRecordsCheckUsage = "broker: usage: broker " + programRecordsCheckForm + ", one file of program records and nothing else"

func runProgramRecordsCheck(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+programRecordsCheckName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, programRecordsCheckUsage) }
	listed := flags.String(natsServicesFlag, "", "the value that "+config.NATSServicesVariable+" gives the broker of the stack")
	newGrant := flags.String(newGrantFlag, "", "the dispatch-grant.json of the release that the stack moves to")
	oldGrant := flags.String(oldGrantFlag, "", "the dispatch-grant.json of the release before it")
	path, ok := oneFileArg(flags, args)
	if !ok {
		return 2
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if !given[natsServicesFlag] || given[newGrantFlag] != given[oldGrantFlag] {
		flags.Usage()
		return 2
	}
	services, err := config.RecordServices(*listed)
	if err != nil {
		fmt.Fprintf(stderr, "%s: --%s: %v\n", programRecordsCheckName, natsServicesFlag, err)
		return 2
	}
	refused := func(err error) int {
		for _, line := range strings.Split(err.Error(), "\n") {
			fmt.Fprintf(stderr, "%s: %s: %s\n", programRecordsCheckName, path, line)
		}
		return 1
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return refused(err)
	}
	records, err := natsgrant.ParseProgramRecords(raw, services, natslayout.StoreAccountWords())
	if err != nil {
		return refused(err)
	}
	if given[newGrantFlag] {
		older, olderErr := os.ReadFile(*oldGrant)
		newer, newerErr := os.ReadFile(*newGrant)
		if err := errors.Join(olderErr, newerErr); err != nil {
			return refused(err)
		}
		rights, err := records.NewDispatchRights(older, newer)
		if err != nil {
			return refused(err)
		}
		lines := json.NewEncoder(stdout)
		lines.SetEscapeHTML(false)
		for _, right := range rights {
			if err := lines.Encode(right); err != nil {
				return refused(err)
			}
			reason := "its allow lacks it"
			if right.DeniedBy != "" {
				reason = fmt.Sprintf("its deny %q takes it away", right.DeniedBy)
			}
			fmt.Fprintf(stderr, "%s: %s: Dispatch's record does not give the new right to %s %q: %s\n", programRecordsCheckName, path, right.Direction, right.Subject, reason)
		}
		if len(rights) > 0 {
			return 1
		}
	}
	fmt.Fprintf(stderr, "%s: %s is valid\n", programRecordsCheckName, path)
	return 0
}
