package graph

import (
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func framesWithAnswerTree(frames []model.GraphFrame) []model.GraphFrame {
	var answer core.GoingAnswerTree
	for index, frame := range frames {
		if ending, ok := answer.EndingWithTree(frame.Name, frame.Data); ok {
			frames = slices.Clone(frames)
			frames[index].Data = ending
		}
	}
	return frames
}
