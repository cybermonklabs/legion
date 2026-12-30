package core

import (
	"github.com/jackc/pgx/v5/pgtype"
)

const IssueRunPart = 4000

type IssueFactRows struct {
	Places        []int32       `json:"-" dispatch:"private"`
	First, Second []string      `json:"-" dispatch:"private"`
	Optional      []*string     `json:"-" dispatch:"private"`
	Ids           []pgtype.UUID `json:"-" dispatch:"private"`
	Number        []int64       `json:"-" dispatch:"private"`
	Holds, Also   []bool        `json:"-" dispatch:"private"`

	starts, rows []int32
}

func (facts *IssueFactRows) Index(places int) {
	facts.starts = make([]int32, places+1)
	for _, place := range facts.Places {
		facts.starts[place%IssueRunPart]++
	}
	for place := range places {
		facts.starts[place+1] += facts.starts[place]
	}
	facts.rows = make([]int32, len(facts.Places))
	for row := len(facts.Places) - 1; row >= 0; row-- {
		place := facts.Places[row] % IssueRunPart
		facts.starts[place]--
		facts.rows[facts.starts[place]] = int32(row)
	}
	facts.Places = nil
}

func (facts *IssueFactRows) At(place int) []int32 {
	if facts.starts == nil {
		return nil
	}
	place %= IssueRunPart
	return facts.rows[facts.starts[place]:facts.starts[place+1]]
}

func (facts *IssueFactRows) Share() {
	held := map[string]*string{}
	one := func(text string) *string {
		if held[text] == nil {
			kept := text
			held[text] = &kept
		}
		return held[text]
	}
	for _, texts := range [][]string{facts.First, facts.Second} {
		for row, text := range texts {
			texts[row] = *one(text)
		}
	}
	for row, text := range facts.Optional {
		if text != nil {
			facts.Optional[row] = one(*text)
		}
	}
}
