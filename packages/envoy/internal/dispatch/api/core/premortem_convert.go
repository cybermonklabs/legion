package core

import (
	"slices"
	"strconv"
	"strings"
)

const (
	PremortemWorldClassHeading = "What a world-class implementation looks like"
	PremortemFirstSliceHeading = "The smallest first slice that proves the model"
)

type PremortemRisk struct {
	Number                            int    `json:"-" dispatch:"private"`
	Heading, EarlyWarning, Prevention string `json:"-" dispatch:"private"`
}

type Premortem struct {
	Verdict, WorldClass, FirstSlice string          `json:"-" dispatch:"private"`
	Risks                           []PremortemRisk `json:"-" dispatch:"private"`
}

func (p Premortem) LensVerdict() string {
	return p.Verdict + "\n\n## " + PremortemWorldClassHeading + "\n\n" + p.WorldClass +
		"\n\n## " + PremortemFirstSliceHeading + "\n\n" + p.FirstSlice
}

func (p Premortem) Held() string {
	numbers := make([]string, len(p.Risks))
	run := true
	for index, risk := range p.Risks {
		numbers[index] = strconv.Itoa(risk.Number)
		run = run && risk.Number == p.Risks[0].Number+index
	}
	if run && len(p.Risks) > 1 {
		return numbers[0] + " to " + numbers[len(numbers)-1]
	}
	return strings.Join(numbers, ", ")
}

func (p Premortem) Risk(number int) (PremortemRisk, bool) {
	index := slices.IndexFunc(p.Risks, func(risk PremortemRisk) bool { return risk.Number == number })
	if index < 0 {
		return PremortemRisk{}, false
	}
	return p.Risks[index], true
}
