package core

const (
	// MeaningVectorArmsOff finds no kind there: issues and asks come from the graphs of embeddings.
	MeaningVectorArmsOff MeaningVectorArms = iota
	// MeaningVectorArmsOn finds issues and asks.
	MeaningVectorArmsOn
	// MeaningVectorArmsAll finds documents and comments too. No setting of a server gives it.
	MeaningVectorArmsAll
)
