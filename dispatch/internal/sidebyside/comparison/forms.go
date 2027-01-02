package comparison

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
)

type twoTimes struct {
	use
	texts  [2]string
	digits [2]int
}

// TimeForm is how finely each side wrote the times that differ and pass at one place of Route: the most
// digits of a second's fraction, and some of the times, a base's beside the head's it pairs with. Two times
// that a side made from one reading of its clock share their fraction, so the times kept show two readings
// of each side where the place does; where a side writes whole seconds, the other's fraction tells its
// readings apart. Request is the first request at which one side wrote a whole group of three digits more
// than the other.
type TimeForm struct {
	Route, Place, Table string
	Request             int
	Digits              [2]int
	Times               [2][]string
	readings            [2][]string
}

func groups(digits int) int { return (digits + 2) / 3 }

func fractionOf(text string) string { return timeForm.FindStringSubmatch(text)[2] }

func (f *TimeForm) add(other TimeForm) {
	if f.Request < 0 {
		f.Request = other.Request
	}
	for which := range f.Digits {
		f.Digits[which] = max(f.Digits[which], other.Digits[which])
	}
	for k, base := range other.Times[Base] {
		f.keep([2]string{base, other.Times[Head][k]})
	}
}

func (f *TimeForm) keep(texts [2]string) {
	fresh := false
	for which := range texts {
		if len(f.readings[which]) == 2 {
			continue
		}
		reading := cmp.Or(fractionOf(texts[which]), fractionOf(texts[1-which]))
		if !slices.Contains(f.readings[which], reading) {
			f.readings[which], fresh = append(f.readings[which], reading), true
		}
	}
	if fresh {
		f.Times[Base], f.Times[Head] = append(f.Times[Base], texts[Base]), append(f.Times[Head], texts[Head])
	}
}

func (c *Context) noteTimes(table, place string, times twoTimes) {
	if c.quiet {
		return
	}
	request := -1
	if groups(times.digits[Base]) != groups(times.digits[Head]) {
		request = c.request
	}
	at := passedAt{place: place, route: c.route}
	if c.finest[at] == nil {
		c.finest[at] = &TimeForm{Route: c.route, Place: place, Table: table, Request: -1}
	}
	if request >= 0 && c.finest[at].Request < 0 {
		c.formed[request] = true
	}
	c.finest[at].add(TimeForm{Request: request, Digits: times.digits, Times: [2][]string{{times.texts[Base]}, {times.texts[Head]}}})
}

// NamesTimeForm is whether a TimeForm names the request, so that TimeFormDifferences can charge a
// difference to it.
func (c *Context) NamesTimeForm(request int) bool { return c.formed[request] }

// TimeForms answers how finely each side wrote its times at each place, for TimeFormDifferences.
func (c *Context) TimeForms() []TimeForm {
	forms := make([]TimeForm, 0, len(c.finest))
	for _, form := range c.finest {
		forms = append(forms, *form)
	}
	slices.SortFunc(forms, TimeForm.order)
	return forms
}

func (f TimeForm) order(other TimeForm) int {
	return cmp.Or(cmp.Compare(f.Route, other.Route), cmp.Compare(f.Place, other.Place))
}

// TimeFormDifferences joins the forms of several sequences of requests and answers each place where one
// side wrote its times a whole group of three digits finer than the other. Where the coarser side's times
// show one reading of its clock alone, that one can end in zeros by chance, so the place is answered as passed.
func TimeFormDifferences(forms []TimeForm) ([]Difference, []Passed) {
	joined := map[passedAt]*TimeForm{}
	for _, form := range forms {
		at := passedAt{place: form.Place, route: form.Route}
		if joined[at] == nil {
			joined[at] = &TimeForm{Route: form.Route, Place: form.Place, Table: form.Table, Request: -1}
		}
		joined[at].add(form)
	}
	var found []Difference
	var alone []Passed
	for _, form := range slices.SortedFunc(maps.Values(joined), func(l, r *TimeForm) int { return l.order(*r) }) {
		coarser := Base
		switch l, r := groups(form.Digits[Base]), groups(form.Digits[Head]); {
		case l == r:
			continue
		case r < l:
			coarser = Head
		}
		if len(form.readings[coarser]) < 2 {
			alone = append(alone, Passed{Rule: aLoneTime.Name, Why: aLoneTime.Why, Place: form.Place, Table: form.Table, Route: form.Route, Count: 1})
			continue
		}
		said := func(which Side) string {
			return fmt.Sprintf("%d digits of a second's fraction at most, as in %s", form.Digits[which], form.Times[which][0])
		}
		found = append(found, Difference{Request: form.Request, Where: form.Place, Base: said(Base), Head: said(Head)})
	}
	return found, alone
}
