package agentloop

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"
)

// QuestionBytes is the most bytes of state, instructions and options that Parts puts in one part
// of a long choice. The decision service refuses a question of more than about 32,000 tokens with
// max_tokens_exceeded: measured on 2027-01-01, one choice of 31,328 tokens was answered, and one
// of 255 options and about 40,000 tokens was refused. A byte of a question is at most about one
// token: 33,244 bytes of hexadecimal labels were 31,328 tokens.
const QuestionBytes = 30_000

// RequestBytes is the most bytes of parts that Parts asks in one request. The decision service
// refuses a request of more than about 64,000 tokens, whatever its questions: two choices of
// 62,023 tokens together were answered, and three of 255 options and about 71,000 tokens were
// refused. So two full parts go in one request.
const RequestBytes = 60_000

// PartNear is the share of a part's best option of its own at which that option comes near: Parts
// then asks a last choice where no part chose an option beside None, or where one part chose an
// option at a share below Clear. Measured with the decision model in four runs of 10 tries, on
// rosters of 3,000 and 1,001 agent sessions: where the words named a session that no part chose,
// that session had a share of 0.19 to 0.44 in its part, 0.2 or more in 39 of 40 tries, and the last
// choice chose it in each; where the words named a session that does not exist, the best session
// of a part had at most 0.39, 16 of 100 tries came near, and the last choice chose None in each.
const PartNear = 0.2

// PartOf joins a long choice's id and the number of one of its parts, from 1, into the id that
// the part is asked under.
const PartOf = "#"

// MaxParts is the most parts that the long choices of one decision take together. Batch asks
// nothing of a decision whose choices take more, and returns TooManyParts. The state and the
// instructions go in each part, so a long state leaves little room in a part for options. With
// 3,000 options of about 90 bytes, a state of 1,000 bytes takes 12 parts, one of 20,000 bytes 28,
// one of 29,000 bytes 300 and one of 30,000 bytes 3,000, one option each. So 32 takes those 3,000
// options with a state of up to 21,501 bytes, about 94 options a part, and 8,128 options with a
// short state.
const MaxParts = 32

// PartsAtOnce is the most requests of one decision that Parts asks at once, the one in the caller's
// place among them. So one decision holds at most 4 places, a quarter of the server's 16 call
// slots.
const PartsAtOnce = 4

// TooManyParts is Batch's error for a decision whose long choices take more than MaxParts parts,
// Parts of them. Batch asks none of its questions.
type TooManyParts struct {
	Parts int
}

func (e TooManyParts) Error() string {
	return fmt.Sprintf("agentloop: the long choices of this decision take %d parts, more than the %d of one decision", e.Parts, MaxParts)
}

// Parts asks the questions of one decision. A choice that names its None option and offers more
// options than one question takes, MaxChoices or QuestionBytes, is asked in parts: each part
// offers the choice's Kept options, None among them, and as many of the rest, in the order of
// their keys, as one question takes. Its parts go in requests of at most RequestBytes, beside one
// request with the other questions, PartsAtOnce of them at a time. A decision whose long choices
// take more than MaxParts parts together is asked nothing: Batch returns TooManyParts. A request
// that fails or passes its time is asked again alone, up to Tries times, Pause apart, and the
// others keep their answers; one that still fails fails the decision with its fault and no answer.
//
// The answer to a choice asked in parts follows from the parts' own answers. Where one option
// beside None is chosen, by one part or more, it is that option, with the surest part's answer,
// unless its share there is below Clear and a part that chose None has a best option of its own
// that comes near, at PartNear or more. Where no option beside None is chosen, it is None, as sure
// as the least sure part, unless a part's best option of its own comes near. Where an option comes
// near so, and where parts choose two options or more beside None, a last choice among those
// options and the Kept ones gives the answer; Another is called before it, and an error from it is
// Batch's error.
//
// Ask asks one request. The first request is asked in the caller's place; up to PartsAtOnce-1
// others wait each for a place from Place and ask the requests left in it, and stop waiting once
// no request is left.
type Parts struct {
	Ask     func(ctx context.Context, questions map[string]Question) (DecideResult, error)
	Place   func(ctx context.Context) (release func(), err error)
	Another func(ctx context.Context) error
	State   int
	Tries   int
	Pause   time.Duration
	Clear   float64
}

// Batch asks questions as Parts says, and returns the answers to the questions asked.
func (p Parts) Batch(ctx context.Context, questions map[string]Question) (DecideResult, error) {
	whole, parted := map[string]Question{}, map[string][]Question{}
	for id, question := range questions {
		if parts := p.parts(question); len(parts) > 1 {
			parted[id] = parts
		} else {
			whole[id] = question
		}
	}
	count := 0
	for _, parts := range parted {
		count += len(parts)
	}
	if count > MaxParts {
		return DecideResult{}, TooManyParts{Parts: count}
	}
	if len(parted) == 0 {
		return p.Ask(ctx, questions)
	}
	var requests []map[string]Question
	if len(whole) != 0 {
		requests = append(requests, whole)
	}
	var packed map[string]Question
	size := 0
	for _, id := range slices.Sorted(maps.Keys(parted)) {
		for n, part := range parted[id] {
			bytes := p.size(part)
			if packed == nil || size+bytes > RequestBytes {
				packed, size = map[string]Question{}, 0
				requests = append(requests, packed)
			}
			packed[partID(id, n)] = part
			size += bytes
		}
	}
	found, err := p.all(ctx, requests)
	if err != nil || found.Fault != "" {
		return DecideResult{Usage: found.Usage, Fault: found.Fault, Detail: found.Detail}, err
	}
	answers, last := map[string]Decision{}, map[string]Question{}
	for id := range whole {
		if answer, held := found.Answers[id]; held {
			answers[id] = answer
		}
	}
	for id, parts := range parted {
		decisions := make([]Decision, len(parts))
		for n := range parts {
			decisions[n] = found.Answers[partID(id, n)]
		}
		if answer, again := p.chosen(questions[id], decisions); again != nil {
			last[id] = *again
		} else {
			answers[id] = answer
		}
	}
	if len(last) == 0 {
		return DecideResult{Answers: answers, Usage: found.Usage}, nil
	}
	if p.Another != nil {
		if err := p.Another(ctx); err != nil {
			return DecideResult{Usage: found.Usage}, err
		}
	}
	chosen, err := p.tried(ctx, last)
	usage := SumUsage(found.Usage, chosen.Usage)
	if err != nil || chosen.Fault != "" {
		return DecideResult{Usage: usage, Fault: chosen.Fault, Detail: chosen.Detail}, err
	}
	maps.Copy(answers, chosen.Answers)
	return DecideResult{Answers: answers, Usage: usage}, nil
}

func (p Parts) all(ctx context.Context, requests []map[string]Question) (DecideResult, error) {
	asking, stop := context.WithCancel(ctx)
	defer stop()
	waiting, drained := context.WithCancel(asking)
	defer drained()
	var (
		guard   sync.Mutex
		next    int
		failed  error
		found   = DecideResult{Answers: map[string]Decision{}}
		workers sync.WaitGroup
	)
	take := func() (map[string]Question, bool) {
		guard.Lock()
		defer guard.Unlock()
		if next == len(requests) || failed != nil || found.Fault != "" {
			return nil, false
		}
		if next++; next == len(requests) {
			drained()
		}
		return requests[next-1], true
	}
	serve := func() {
		for {
			request, held := take()
			if !held {
				return
			}
			got, err := p.tried(asking, request)
			guard.Lock()
			found.Usage = SumUsage(found.Usage, got.Usage)
			switch {
			case failed != nil || found.Fault != "":
			case err != nil:
				failed = err
				stop()
			case got.Fault != "":
				found.Fault, found.Detail = got.Fault, got.Detail
				stop()
			default:
				maps.Copy(found.Answers, got.Answers)
			}
			guard.Unlock()
		}
	}
	for range min(len(requests), PartsAtOnce) - 1 {
		workers.Go(func() {
			if p.Place != nil {
				release, err := p.Place(waiting)
				if err != nil {
					return
				}
				defer release()
			}
			serve()
		})
	}
	serve()
	workers.Wait()
	if failed != nil {
		return DecideResult{Usage: found.Usage}, failed
	}
	if found.Fault != "" {
		found.Answers = nil
	}
	return found, nil
}

func (p Parts) tried(ctx context.Context, questions map[string]Question) (DecideResult, error) {
	var spent Usage
	for try := 1; ; try++ {
		result, err := p.Ask(ctx, questions)
		result.Usage = SumUsage(spent, result.Usage)
		if err == nil && result.Fault == "" {
			for _, id := range slices.Sorted(maps.Keys(questions)) {
				if _, held := result.Answers[id]; !held {
					result = DecideResult{Usage: result.Usage, Fault: FaultMalformed, Detail: fmt.Sprintf("the answer holds no answer to %s", id)}
					break
				}
			}
		}
		if err != nil || result.Fault == "" || try >= p.Tries {
			return result, err
		}
		spent = result.Usage
		pause := time.NewTimer(p.Pause)
		select {
		case <-ctx.Done():
			pause.Stop()
			return result, ctx.Err()
		case <-pause.C:
		}
	}
}

func (p Parts) parts(question Question) []Question {
	options, _ := LongChoice(question)
	if _, offered := options[question.None]; !offered || question.None == "" || len(options) <= MaxChoices && p.size(question) <= QuestionBytes {
		return nil
	}
	kept := keptOf(question, options)
	base := p.size(offering(question, options, kept))
	var (
		parts []Question
		keys  []string
	)
	size := base
	for _, key := range slices.Sorted(maps.Keys(options)) {
		if slices.Contains(kept, key) {
			continue
		}
		name, _ := json.Marshal(key)
		label, _ := json.Marshal(options[key])
		bytes := len(name) + len(label) + 2
		if len(keys) != 0 && (len(kept)+len(keys) >= MaxChoices || size+bytes > QuestionBytes) {
			parts = append(parts, offering(question, options, slices.Concat(kept, keys)))
			keys, size = nil, base
		}
		keys = append(keys, key)
		size += bytes
	}
	return append(parts, offering(question, options, slices.Concat(kept, keys)))
}

func (p Parts) size(question Question) int {
	return p.State + len(question.Instructions) + len(question.Criteria)
}

func (p Parts) chosen(question Question, decisions []Decision) (Decision, *Question) {
	var options map[string]string
	_ = json.Unmarshal(question.Criteria, &options)
	kept := keptOf(question, options)
	var named, best, beside []string
	for _, decision := range decisions {
		if _, offered := options[decision.Choice]; offered && decision.Choice != question.None && !slices.Contains(named, decision.Choice) {
			named = append(named, decision.Choice)
		}
		top := ""
		for _, key := range slices.Sorted(maps.Keys(decision.Probabilities)) {
			if _, offered := options[key]; offered && !slices.Contains(kept, key) && (top == "" || decision.Probabilities[key] > decision.Probabilities[top]) {
				top = key
			}
		}
		if top != "" && !slices.Contains(best, top) {
			best = append(best, top)
		}
		if top != "" && decision.Choice == question.None && decision.Probabilities[top] >= PartNear && !slices.Contains(beside, top) {
			beside = append(beside, top)
		}
	}
	switch {
	case len(named) == 1:
		surest := Decision{Confidence: -1}
		for _, decision := range decisions {
			if decision.Choice == named[0] && decision.Confidence > surest.Confidence {
				surest = decision
			}
		}
		share, given := surest.Probabilities[named[0]]
		if !given {
			share = surest.Confidence
		}
		if share >= p.Clear || len(beside) == 0 {
			return surest, nil
		}
		again := offering(question, options, slices.Concat(kept, named, beside))
		return Decision{}, &again
	case len(named) > 1:
		again := offering(question, options, slices.Concat(kept, named))
		return Decision{}, &again
	case len(beside) != 0:
		again := offering(question, options, slices.Concat(kept, best))
		return Decision{}, &again
	}
	least := 1.0
	for _, decision := range decisions {
		least = min(least, decision.Confidence)
	}
	return Decision{Type: question.Type, Choice: question.None, Confidence: least, Probabilities: map[string]float64{question.None: least}}, nil
}

// LongChoice is the options of question, and whether it is a choice that offers more of them than
// MaxChoices.
func LongChoice(question Question) (map[string]string, bool) {
	var options map[string]string
	if question.Type != "choice" || json.Unmarshal(question.Criteria, &options) != nil {
		return nil, false
	}
	return options, len(options) > MaxChoices
}

func partID(id string, n int) string {
	return id + PartOf + strconv.Itoa(n+1)
}

func keptOf(question Question, options map[string]string) []string {
	var kept []string
	for _, key := range slices.Concat([]string{question.None}, question.Kept) {
		if _, offered := options[key]; offered && !slices.Contains(kept, key) {
			kept = append(kept, key)
		}
	}
	return kept
}

func offering(question Question, options map[string]string, keys []string) Question {
	offered := make(map[string]string, len(keys))
	for _, key := range keys {
		offered[key] = options[key]
	}
	criteria, _ := json.Marshal(offered)
	return Question{Type: question.Type, Instructions: question.Instructions, Criteria: criteria}
}
