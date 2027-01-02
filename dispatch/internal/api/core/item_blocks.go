package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func BlockEmbedding(states map[string]string, blockID string) string {
	if state, covered := states[blockID]; covered {
		return state
	}
	return model.BlockNotEmbedded
}
