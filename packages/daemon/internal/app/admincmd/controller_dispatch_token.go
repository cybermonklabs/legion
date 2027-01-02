package admincmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
)

var controllerDispatchTradeWait = 60 * time.Second

func init() {
	programbound.Register(&controllerDispatchTradeWait)
}

func controllerCheckSession() string { return "legion-controller-start-" + uuid.NewString() }

func controllerDispatchBroker(ctx context.Context, stderr io.Writer) error {
	daemon.RecordBrokerTLSTimeouts(clicmd.TLSTimeoutRecorder("legion", stderr))
	trade, err := clicmd.MachineBrokerTrade(os.Getenv, controllerCheckSession(),
		"the controller's Dispatch credential is this machine's own identity", "the controller's")
	if err != nil {
		return err
	}
	timed, cancel := context.WithTimeout(ctx, programbound.Of(&controllerDispatchTradeWait))
	defer cancel()
	token, err := trade.Client.Token(timed)
	if err != nil {
		return fmt.Errorf("the controller's Dispatch credential cannot be minted at %s: %w", trade.Broker, err)
	}
	fmt.Fprintf(stderr, "[legion] the controller's Dispatch credential is this machine's own: %s trades %s under a session name of its own for a token bound to the session's key, which the session mints and renews itself under its own session id (this check's own trade expires %s); no token is written down and no bearer is handed to Oh My Pi\n",
		trade.Broker, trade.Identity.Describe(), token.Expiry.UTC().Format(time.RFC3339))
	return nil
}
