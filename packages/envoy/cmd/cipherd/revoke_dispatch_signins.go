package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
)

const revokeDispatchSignInsCommand = "revoke-dispatch-signins"

func revokeDispatchSignIns(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", revokeDispatchSignInsCommand, err)
		return 1
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", revokeDispatchSignInsCommand, err)
		return 1
	}
	defer st.Close()
	enrollments, err := enroll.New(&enroll.Service{Store: st}, requests.PendingEnder{})
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", revokeDispatchSignInsCommand, err)
		return 1
	}
	revoked, err := enrollments.RevokeDispatchSignIns(ctx)
	fmt.Fprintf(stdout, "%s: revoked %s\n", revokeDispatchSignInsCommand, counted(revoked, "Dispatch sign-in"))
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", revokeDispatchSignInsCommand, err)
		return 1
	}
	return 0
}
