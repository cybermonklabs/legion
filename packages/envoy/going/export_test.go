package going

func (a *Answerer) SetAskAgain(times int) { a.askAgain = times }

const (
	NoLinkRead                = noLinkRead
	NoAnswerBesideItems       = noAnswerBesideItems
	NoneWithoutRead           = noneWithoutRead
	CountsWithoutRead         = countsWithoutRead
	ChartWithoutRead          = chartWithoutRead
	UncheckedAnswer           = uncheckedAnswer
	BlockNoneGuide            = blockNoneGuide
	IncompleteSearch          = incompleteSearch
	IncompleteSearchFoundNone = incompleteSearchFoundNone
)
