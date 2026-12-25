package admit

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func startsAt(starts []record.SuperviseRequest) []string {
	named := make([]string, len(starts))
	for i, start := range starts {
		named[i] = fmt.Sprintf("generation %d, entry %d", start.Generation, start.Entry)
	}
	return named
}
