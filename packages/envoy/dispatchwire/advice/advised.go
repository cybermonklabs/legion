package advice

// Advised is the advice member of a write's answer, for a reader that takes the advice apart from
// the rest of the answer.
type Advised[Hit any] struct {
	Advice *WriteAdvice[Hit] `json:"advice"`
}
