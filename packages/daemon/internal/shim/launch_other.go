//go:build !linux

package shim

import (
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func launchDataFile([]string) (*os.File, error) { return nil, launchreport.ErrUnsupported }

// RunLaunchSlot refuses on systems without the launch reporting transport.
func RunLaunchSlot(_ []string, stderr io.Writer) int {
	_, _ = fmt.Fprintf(stderr, "legion worker-shim %s: %v\n", shimwire.LaunchSlotSubcommand, launchreport.ErrUnsupported)
	return 127
}

// RunLaunchHelper refuses on systems without child user namespaces.
func RunLaunchHelper(_ []string, stderr io.Writer) int {
	_, _ = fmt.Fprintf(stderr, "legion worker-shim %s: %v\n", shimwire.LaunchHelperSubcommand, launchreport.ErrUnsupported)
	return 127
}
