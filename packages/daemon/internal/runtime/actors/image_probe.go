package actors

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func checkImageProbe(contract int, answer shimwire.LauncherProbeResult) error {
	if answer.Error != "" {
		return fmt.Errorf("actor image probe refused: %s", answer.Error)
	}
	var okLine string
	for line := range strings.SplitSeq(answer.Output, "\n") {
		if !strings.HasPrefix(line, bootprobe.OKPrefix+" ") {
			continue
		}
		if okLine != "" {
			return errors.New("actor image probe reported more than one OK line")
		}
		okLine = line
	}
	got, exists := bootprobe.ConfirmedContract(okLine)
	if !exists || strings.Count(okLine, " daemon-api-version=") != 1 {
		return errors.New("actor image probe did not confirm its daemon API version")
	}
	if got != contract {
		return fmt.Errorf("actor image probe confirmed daemon API version %d, want %d", got, contract)
	}
	return nil
}

func (l *Launcher) ProbeImage(ctx context.Context, role claim.Role, contract int) (bootprobe.ImageReport, error) {
	if contract < 1 {
		return bootprobe.ImageReport{}, errors.New("actor image probe requires a positive API version")
	}
	s, err := l.wait(ctx, role)
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	request := shimwire.LauncherProbe{ID: fmt.Sprintf("image-probe-%d", contract), DaemonAPIVersion: contract}
	frame, err := s.ask(ctx, responseKey(shimwire.LauncherProbeResult{ID: request.ID}), request)
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	answer := frame.(shimwire.LauncherProbeResult)
	if err := checkImageProbe(contract, answer); err != nil {
		return bootprobe.ImageReport{}, err
	}
	return bootprobe.ImageReport{ModelFallback: bootprobe.ModelFallback(answer.Output)}, nil
}
