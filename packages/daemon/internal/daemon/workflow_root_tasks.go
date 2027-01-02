package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func resumeJSON(waiting *record.Awaiting) ([]byte, error) {
	if waiting == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(waiting)
	if err != nil {
		return nil, fmt.Errorf("encode the wait a resume task answers: %w", err)
	}
	return encoded, nil
}
