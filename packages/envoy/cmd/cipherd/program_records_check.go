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
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	programRecordsCommand      = "program-records"
	programRecordsCheckCommand = "check"
	programRecordsCheckName    = programRecordsCommand + " " + programRecordsCheckCommand
	programRecordsFirstCommand = "first"
	programRecordsFirstForm    = programRecordsCommand + " " + programRecordsFirstCommand

	natsServicesFlag = "nats-services"
	googleIssuerFlag = "google-oidc-issuer"
	oldGrantFlag     = "old-grant"
)

const programRecordsCheckForm = programRecordsCheckName + " <file> --" + natsServicesFlag + " '<entries>' [--" + googleIssuerFlag + " <issuer>] [--" + oldGrantFlag + " <dispatch-grant.json of an earlier release>]"

const programRecordsCheckUsage = "broker: usage: broker " + programRecordsCheckForm + ", one file of program records and nothing else, or broker " + programRecordsFirstForm

func runProgramRecords(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) > 0 && args[0] == programRecordsCheckCommand:
		return runProgramRecordsCheck(args[1:], stdout, stderr)
	case len(args) == 1 && args[0] == programRecordsFirstCommand:
		first, err := natsgrant.FirstProgramRecords(natslayout.StoreAccountWords())
		if err == nil {
			_, err = stdout.Write(first)
		}
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", programRecordsFirstForm, err)
			return 1
		}
		return 0
	}
	fmt.Fprintln(stderr, programRecordsCheckUsage)
	return 2
}

func runProgramRecordsCheck(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+programRecordsCheckName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, programRecordsCheckUsage) }
	listed := flags.String(natsServicesFlag, "", "the value that "+config.NATSServicesVariable+" gives the broker of the stack")
	googleIssuer := flags.String(googleIssuerFlag, "", "the value that BROKER_GOOGLE_OIDC_ISSUER gives the broker of the stack, where it is set")
	oldGrant := flags.String(oldGrantFlag, "", "the dispatch-grant.json of an earlier release, to compare this one with")
	path, ok := oneFileArg(flags, args)
	if !ok {
		return 2
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if !given[natsServicesFlag] {
		flags.Usage()
		return 2
	}
	services, err := config.RecordServices(*listed)
	if err == nil && len(services) == 0 {
		err = errors.New("it lists no service, and the file is judged by the services of its stack")
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: --%s: %v\n", programRecordsCheckName, natsServicesFlag, err)
		return 2
	}
	issuer := strings.TrimSpace(*googleIssuer)
	if err := oidc.IssuerRefusal("--"+googleIssuerFlag, issuer); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", programRecordsCheckName, err)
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
	records, err := natsgrant.ParseProgramRecords(raw, services, natslayout.StoreAccountWords(), natsgrant.WithGoogleIssuer(issuer))
	if err != nil {
		return refused(err)
	}
	if given[oldGrantFlag] {
		older, err := os.ReadFile(*oldGrant)
		if err != nil {
			return refused(err)
		}
		rights, err := records.NewDispatchRights(older)
		if err != nil {
			return refused(err)
		}
		lines := json.NewEncoder(stdout)
		lines.SetEscapeHTML(false)
		for _, right := range rights {
			if err := lines.Encode(right); err != nil {
				return refused(err)
			}
			reason, change := "its allow lacks it", "add the right"
			if right.DeniedBy != "" {
				reason, change = fmt.Sprintf("its deny %q takes it away", right.DeniedBy), "remove that deny"
			}
			switch {
			case right.ManualReview != "":
				reason += "; decide on the record by hand: " + right.ManualReview
			case len(right.TakenOut) > 0:
				reason += fmt.Sprintf("; the record withholds %q too, so deny these parts as you %s", right.TakenOut, change)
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
