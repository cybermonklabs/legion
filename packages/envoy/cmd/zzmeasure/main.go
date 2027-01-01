package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	goingroutes "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type sentence struct {
	ID      string     `json:"id"`
	Words   string     `json:"words"`
	Issue   string     `json:"issue,omitempty"`
	Project string     `json:"project,omitempty"`
	Path    string     `json:"path,omitempty"`
	Want    [][]string `json:"want"`
}

type call struct {
	Questions map[string]string             `json:"questions"`
	Answers   map[string]agentloop.Decision `json:"answers"`
}

type run struct {
	ID     string   `json:"id"`
	Try    int      `json:"try"`
	Chosen []string `json:"chosen"`
	Calls  []call   `json:"calls"`
	Loss   string   `json:"loss"`
	Err    string   `json:"err,omitempty"`
}

type recorder struct {
	decider *core.Decider
	calls   []call
	edits   map[string]string
}

func (r *recorder) edited(questions map[string]agentloop.Question) map[string]agentloop.Question {
	if len(r.edits) == 0 {
		return questions
	}
	out := map[string]agentloop.Question{}
	for id, question := range questions {
		var options map[string]string
		if question.Type == "choice" && json.Unmarshal(question.Criteria, &options) == nil {
			for name, words := range r.edits {
				if target, only := strings.CutSuffix(name, "@nowrite"); only {
					if strings.HasPrefix(options[target], "No write") {
						options[target] = words
					}
					continue
				}
				if _, held := options[name]; !held && words == "" {
					continue
				}
				if words == "" {
					delete(options, name)
				} else {
					options[name] = words
				}
			}
			question.Criteria, _ = json.Marshal(options)
		}
		out[id] = question
	}
	return out
}

const otherHalf = "other"

func (r *recorder) split(questions map[string]agentloop.Question) (map[string]agentloop.Question, map[string][2]string) {
	if os.Getenv("ZZ_SPLIT") == "" {
		return questions, nil
	}
	out := map[string]agentloop.Question{}
	halves := map[string][2]string{}
	for id, question := range questions {
		var options map[string]string
		if question.Type != "choice" || json.Unmarshal(question.Criteria, &options) != nil || len(options) < 60 {
			out[id] = question
			continue
		}
		names := slices.Sorted(maps.Keys(options))
		var parts [2]map[string]string
		for at := range parts {
			parts[at] = map[string]string{otherHalf: "Another write, which this list does not hold."}
		}
		for at, name := range names {
			if name == "none" {
				parts[0][name], parts[1][name] = options[name], options[name]
				continue
			}
			parts[at%2][name] = options[name]
		}
		ids := [2]string{id + "#a", id + "#b"}
		for at := range parts {
			q := question
			q.Criteria, _ = json.Marshal(parts[at])
			out[ids[at]] = q
		}
		halves[id] = ids
	}
	return out, halves
}

func merged(found map[string]agentloop.Decision, halves map[string][2]string) map[string]agentloop.Decision {
	for id, ids := range halves {
		a, b := found[ids[0]], found[ids[1]]
		delete(found, ids[0])
		delete(found, ids[1])
		probs := map[string]float64{}
		for name, p := range a.Probabilities {
			if name != otherHalf && name != "none" {
				probs[name] += p * b.Probabilities[otherHalf]
			}
		}
		for name, p := range b.Probabilities {
			if name != otherHalf && name != "none" {
				probs[name] += p * a.Probabilities[otherHalf]
			}
		}
		probs["none"] = a.Probabilities["none"] * b.Probabilities["none"]
		total := 0.0
		for _, p := range probs {
			total += p
		}
		best := ""
		for name, p := range probs {
			if total > 0 {
				probs[name] = p / total
			}
			if best == "" || probs[name] > probs[best] || probs[name] == probs[best] && name < best {
				best = name
			}
		}
		found[id] = agentloop.Decision{Choice: best, Confidence: probs[best], Probabilities: probs}
	}
	return found
}

func ordered(questions map[string]agentloop.Question) map[string]agentloop.Question {
	seed := os.Getenv("ZZ_ORDER")
	if seed == "" {
		return questions
	}
	var n uint64
	for _, c := range seed {
		n = n*31 + uint64(c)
	}
	out := map[string]agentloop.Question{}
	for id, question := range questions {
		var options map[string]string
		if question.Type != "choice" || json.Unmarshal(question.Criteria, &options) != nil || len(options) < 30 {
			out[id] = question
			continue
		}
		names := slices.Sorted(maps.Keys(options))
		switch {
		case strings.HasPrefix(seed, "groups:"):
			names, options = deliberate(options, seed)
		case strings.HasPrefix(seed, "hash:"):
			names = hashOrder(options, seed, id)
		case seed == "nonefirst":
			names = slices.DeleteFunc(names, func(name string) bool { return name == "none" })
			if _, held := options["none"]; held {
				names = append([]string{"none"}, names...)
			}
		case seed == "reverse":
			slices.Reverse(names)
		default:
			shuffle := rand.New(rand.NewPCG(n, 7))
			shuffle.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
		}
		var b strings.Builder
		b.WriteString("{")
		for at, name := range names {
			if at > 0 {
				b.WriteString(",")
			}
			key, _ := json.Marshal(name)
			value, _ := json.Marshal(options[name])
			b.Write(key)
			b.WriteString(":")
			b.Write(value)
		}
		b.WriteString("}")
		question.Criteria = json.RawMessage(b.String())
		out[id] = question
	}
	return out
}

func (r *recorder) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	questions = r.edited(questions)
	questions, halves := r.split(questions)
	questions, pairs := paired(questions)
	questions = ordered(questions)
	shown := map[string]string{}
	for id, question := range questions {
		shown[id] = question.Type + ": " + question.Instructions + " " + string(question.Criteria)
	}
	var last error
	for range 3 {
		result, err := r.decider.Decide(ctx, questions, state)
		if err == nil && result.Fault == "" {
			answers := averaged(merged(result.Answers, halves), pairs)
			r.calls = append(r.calls, call{Questions: shown, Answers: answers})
			return answers, nil
		}
		last = fmt.Errorf("decide: %v %s %s", err, result.Fault, result.Detail)
		time.Sleep(2 * time.Second)
	}
	return nil, last
}

func (r *recorder) Issue(context.Context, string) (changeplan.Issue, bool, error) {
	return changeplan.Issue{}, false, nil
}
func (r *recorder) Issues(context.Context, changeplan.Filter) ([]changeplan.Issue, int, error) {
	return nil, 0, nil
}
func (r *recorder) Labels(context.Context, string) ([]string, error)          { return nil, nil }
func (r *recorder) Closest(context.Context, string, string) ([]string, error) { return nil, nil }
func (r *recorder) Text(context.Context, string) (string, error)              { return "", nil }
func (r *recorder) People(context.Context) ([]changeplan.Person, error)       { return nil, nil }
func (r *recorder) Projects(context.Context) ([]string, error)                { return nil, nil }
func (r *recorder) Read(context.Context, string, url.Values) (json.RawMessage, bool, error) {
	return nil, false, nil
}
func (r *recorder) Write(context.Context, string, string) (string, error) { return "", nil }
func (r *recorder) Note(context.Context, string) error                    { return nil }

func main() {
	sentences := flag.String("sentences", "", "JSON file of sentences")
	out := flag.String("out", "", "JSONL file of runs")
	tokenFile := flag.String("token-file", "", "decision model token file")
	tries := flag.Int("tries", 3, "runs per sentence")
	list := flag.Bool("list", false, "print the catalogue's writes and exit")
	workers := flag.Int("workers", 6, "parallel runs")
	editFile := flag.String("edit", "", "JSON file: option name to new words, empty to drop it")
	labelFile := flag.String("labels", "", "JSON file of label cases")
	replayFile := flag.String("replay", "", "JSON file of decision requests to replay")
	plansFile := flag.String("plans", "", "JSON file of whole-plan cases")
	seedFile := flag.String("seed", "", "eval seed.json for -plans")
	flag.Parse()
	edits := map[string]string{}
	if *editFile != "" {
		raw, err := os.ReadFile(*editFile)
		if err != nil {
			panic(err)
		}
		if err := json.Unmarshal(raw, &edits); err != nil {
			panic(err)
		}
	}
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		panic(err)
	}
	zzCatalogue = catalogue
	if *list {
		for _, operation := range catalogue.Operations() {
			if operation.Writes() {
				fmt.Printf("%s\t%s\t%s\n", operation.Group, operation.Name, operation.Head())
			}
		}
		return
	}
	decider, measured := goingroutes.NewDecider(agentloop.Model{
		Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: "https://api.typesafe.ai", Token: going.FileTokenSource{Path: *tokenFile}.Token},
		ID:       "jev-latest",
	})
	if !measured {
		panic("jev-latest is not measured")
	}
	if *labelFile != "" {
		runLabels(decider, *labelFile, *tries)
		return
	}
	if *plansFile != "" {
		runPlans(catalogue, &recorder{decider: decider, edits: edits}, *seedFile, *plansFile, *tries, *workers)
		return
	}
	if *replayFile != "" {
		runReplay(decider, *replayFile, *tries)
		return
	}
	raw, err := os.ReadFile(*sentences)
	if err != nil {
		panic(err)
	}
	var all []sentence
	if err := json.Unmarshal(raw, &all); err != nil {
		panic(err)
	}
	type job struct {
		s   sentence
		try int
	}
	jobs := make(chan job)
	var mu sync.Mutex
	var runs []run
	var wg sync.WaitGroup
	for range *workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				r := &recorder{decider: decider, edits: edits}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				chosen, err := changeplan.ChooseOperations(ctx, r, changeplan.Request{Words: j.s.Words, Issue: j.s.Issue, Project: j.s.Project, Path: j.s.Path}, catalogue)
				cancel()
				one := run{ID: j.s.ID, Try: j.try, Chosen: chosen, Calls: r.calls}
				if err != nil {
					one.Err = err.Error()
				}
				one.Loss = loss(catalogue, j.s, one)
				mu.Lock()
				runs = append(runs, one)
				mu.Unlock()
			}
		}()
	}
	for _, s := range all {
		for try := 1; try <= *tries; try++ {
			jobs <- job{s, try}
		}
	}
	close(jobs)
	wg.Wait()
	sort.Slice(runs, func(a, b int) bool {
		if runs[a].ID != runs[b].ID {
			return runs[a].ID < runs[b].ID
		}
		return runs[a].Try < runs[b].Try
	})
	f, err := os.Create(*out)
	if err != nil {
		panic(err)
	}
	enc := json.NewEncoder(f)
	for _, one := range runs {
		_ = enc.Encode(one)
	}
	_ = f.Close()
	losses := map[string]int{}
	passed := 0
	for _, one := range runs {
		if one.Loss == "" {
			passed++
			continue
		}
		kind, _, _ := strings.Cut(one.Loss, ":")
		losses[kind]++
	}
	fmt.Printf("runs %d passed %d\n", len(runs), passed)
	for _, kind := range slices.Sorted(func(yield func(string) bool) {
		for k := range losses {
			if !yield(k) {
				return
			}
		}
	}) {
		fmt.Printf("%-24s %d\n", kind, losses[kind])
	}
	for _, s := range all {
		var marks []string
		for _, one := range runs {
			if one.ID == s.ID {
				marks = append(marks, cmpOr(one.Loss, "ok"))
			}
		}
		fmt.Printf("%s\t%s\t%s\n", s.ID, strings.Join(marks, " | "), s.Words)
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func groupOf(catalogue goingapi.Catalogue, name string) string {
	operation, held := catalogue.Named(name)
	if !held {
		return ""
	}
	return operation.Group
}

func loss(catalogue goingapi.Catalogue, s sentence, one run) string {
	if one.Err != "" {
		return "error: " + one.Err
	}
	covered := 0
	for _, alternatives := range s.Want {
		if slices.ContainsFunc(one.Chosen, func(name string) bool { return slices.Contains(alternatives, name) }) {
			covered++
		}
	}
	if len(s.Want) == 0 {
		if len(one.Chosen) == 0 {
			return ""
		}
		return "chose a write for no-write words: " + strings.Join(one.Chosen, ", ")
	}
	if covered == len(s.Want) {
		return ""
	}
	if len(one.Calls) == 0 {
		return "no decision"
	}
	first := one.Calls[0].Answers
	switch {
	case first["group"].Choice == "nothing":
		return fmt.Sprintf("group-nothing: p=%.2f", first["group"].Probabilities["nothing"])
	case first["instructs"].Noul <= 0.5:
		return fmt.Sprintf("instructs: %.2f", first["instructs"].Noul)
	}
	wantGroups := map[string]bool{}
	for _, name := range s.Want[0] {
		wantGroups[groupOf(catalogue, name)] = true
	}
	if len(one.Calls) < 2 {
		return "no route call"
	}
	second := one.Calls[1].Answers
	route := second["route"]
	if !strings.Contains(one.Calls[1].Questions["route"], `"`+s.Want[0][0]+`"`) && !anyOffered(one.Calls[1].Questions["route"], s.Want[0]) {
		return fmt.Sprintf("group-wrong: chose %s (want %v)", first["group"].Choice, keys(wantGroups))
	}
	switch {
	case route.Choice == "none":
		return fmt.Sprintf("route-none: p=%.2f", route.Probabilities["none"])
	case !slices.Contains(s.Want[0], route.Choice) && first["several"].Noul <= 0.5 || covered == 0 && !slices.Contains(s.Want[0], route.Choice):
		return fmt.Sprintf("route-wrong: %s p=%.2f", route.Choice, route.Probabilities[route.Choice])
	case len(one.Chosen) == 0:
		return fmt.Sprintf("route-floor: %s p=%.2f", route.Choice, route.Probabilities[route.Choice])
	}
	if len(s.Want) > 1 && first["several"].Noul <= 0.5 {
		return fmt.Sprintf("several: %.2f", first["several"].Noul)
	}
	return "next: chose " + strings.Join(one.Chosen, ", ")
}

func anyOffered(question string, names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(question, `"`+name+`"`) })
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
