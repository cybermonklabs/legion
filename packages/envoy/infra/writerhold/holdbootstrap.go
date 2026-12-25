package writerhold

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/infra/internal/heldinputs"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

const actionBootstrap = "bootstrap"

const bootstrapUsage = `usage: envoy-infra hold bootstrap --broker-url U --token-file F --verify-keys K
           --signing-key-secret projects/P/secrets/` + SigningKeySecret + `
           [--inputs F | --list-inputs]

  Writes a stack's first hold row, released, into an empty hold log, then reads the row, one that was
  there already included, and prints its generation, its phase and that it verifies. It begins no
  hold and dials no hub. A log that has entries and no row is a lost row, which hold restore brings
  back.
  --inputs names a file of the flags' values, one name=value per line, and --list-inputs prints
  their names.

Exit codes: 0 the row is released and verifies; 1 it is not released, or refused; 2 a usage error, or
UNKNOWN: a row that does not read or does not verify.
`

func bootstrapCommand(ctx context.Context, args []string, stdout, stderr io.Writer, d Deps) int {
	const program = "envoy-infra hold " + actionBootstrap
	var h HubFlags
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	h.registerBroker(flags)
	inputs := heldinputs.New(flags)
	inputs.Required("broker-url", "token-file", "verify-keys", "signing-key-secret")
	if code := inputs.Parse(args, actionBootstrap, bootstrapUsage, stdout, stderr); code >= 0 {
		return code
	}
	return ExitCode(stderr, program, bootstrap(ctx, h, stdout, d))
}

// bootstrap reads the row on every path it goes on from, so a rerun after a cut run ends as the whole
// run would.
func bootstrap(ctx context.Context, h HubFlags, stdout io.Writer, d Deps) error {
	records, err := d.Records(ctx, h, true)
	if err != nil {
		return err
	}
	err = records.Bootstrap(ctx)
	var lost *holdrecord.RestoreGenError
	var refused *holdrecord.RouteError
	switch {
	case errors.As(err, &lost):
		return refusef(StepPreflight, "the hold log has entries and the row is lost, so it is no first row%s: bring it back with `hold restore`", brokerSays(err))
	case errors.As(err, &refused) && refused.Code == "row_exists":
	case err != nil:
		return restoreUnknown(err)
	}
	row, err := records.Row(ctx)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "the hold row: gen %d, phase %s, verifies\n", row.Gen, row.Phase); err != nil {
		return err
	}
	if row.Phase != natsgrant.OperatorPhaseReleased {
		return refusef(StepPreflight, "the hold row is %s under hold %s, not released", row.Phase, row.HoldID)
	}
	return nil
}
