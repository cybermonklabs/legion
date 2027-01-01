package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type seedIssue struct {
	Key      string   `json:"key"`
	Title    string   `json:"title"`
	Status   string   `json:"status"`
	Priority *int     `json:"priority"`
	Labels   []string `json:"labels"`
	Parent   *string  `json:"parent"`
	Assignee *string  `json:"assignee"`
	Spec     string   `json:"spec"`
}

type seedBoard struct {
	Now    string `json:"now"`
	People []struct {
		Login string `json:"login"`
		Name  string `json:"name"`
	} `json:"people"`
	Projects []struct {
		Key        string `json:"key"`
		Visibility string `json:"visibility"`
	} `json:"projects"`
	Issues []seedIssue `json:"issues"`
}

type planCase struct {
	ID      string `json:"id"`
	Words   string `json:"words"`
	Issue   string `json:"issue,omitempty"`
	Project string `json:"project,omitempty"`
	Path    string `json:"path,omitempty"`
}

type planSource struct {
	*recorder
	board *seedBoard
	mu    sync.Mutex
	reads []string
	notes []string
}

func projectOf(key string) string { return strings.SplitN(key, "-", 2)[0] }

func (s *planSource) issue(i seedIssue) changeplan.Issue {
	return changeplan.Issue{Key: i.Key, Project: projectOf(i.Key), Title: i.Title, Status: i.Status, Priority: i.Priority,
		Labels: slices.Clone(i.Labels), Parent: i.Parent, Assignee: i.Assignee}
}

func (s *planSource) visible(key string) bool {
	for _, p := range s.board.Projects {
		if p.Key == projectOf(key) {
			return p.Visibility != "private"
		}
	}
	return false
}

func (s *planSource) Issue(_ context.Context, key string) (changeplan.Issue, bool, error) {
	for _, i := range s.board.Issues {
		if i.Key == key && s.visible(key) {
			return s.issue(i), true, nil
		}
	}
	return changeplan.Issue{}, false, nil
}

func (s *planSource) Issues(_ context.Context, f changeplan.Filter) ([]changeplan.Issue, int, error) {
	var found []changeplan.Issue
	for _, i := range s.board.Issues {
		if !s.visible(i.Key) || f.Project != "" && projectOf(i.Key) != f.Project {
			continue
		}
		if f.Parent != "" && (i.Parent == nil || *i.Parent != f.Parent) {
			continue
		}
		if len(f.Statuses) != 0 && !slices.Contains(f.Statuses, i.Status) || f.Open && (i.Status == "done" || i.Status == "cancelled") {
			continue
		}
		if len(f.Labels) != 0 && !slices.ContainsFunc(f.Labels, func(l string) bool { return slices.Contains(i.Labels, l) }) {
			continue
		}
		if len(f.Priorities) != 0 && (i.Priority == nil || !slices.Contains(f.Priorities, *i.Priority)) {
			continue
		}
		found = append(found, s.issue(i))
	}
	return found, len(found), nil
}

func (s *planSource) Labels(_ context.Context, project string) ([]string, error) {
	var labels []string
	for _, i := range s.board.Issues {
		if projectOf(i.Key) == project {
			for _, l := range i.Labels {
				if !slices.Contains(labels, l) {
					labels = append(labels, l)
				}
			}
		}
	}
	slices.Sort(labels)
	return labels, nil
}

func (s *planSource) Text(_ context.Context, key string) (string, error) {
	for _, i := range s.board.Issues {
		if i.Key == key {
			return i.Spec, nil
		}
	}
	return "", nil
}

func (s *planSource) People(context.Context) ([]changeplan.Person, error) {
	var people []changeplan.Person
	for _, p := range s.board.People {
		people = append(people, changeplan.Person{Email: p.Login, Name: p.Name})
	}
	return people, nil
}

func (s *planSource) Projects(context.Context) ([]string, error) {
	var keys []string
	for _, p := range s.board.Projects {
		if p.Visibility != "private" {
			keys = append(keys, p.Key)
		}
	}
	return keys, nil
}

func (s *planSource) Read(_ context.Context, path string, query url.Values) (json.RawMessage, bool, error) {
	s.mu.Lock()
	s.reads = append(s.reads, path+"?"+query.Encode())
	s.mu.Unlock()
	return nil, false, nil
}

func (s *planSource) Note(_ context.Context, label string) error {
	s.mu.Lock()
	s.notes = append(s.notes, label)
	s.mu.Unlock()
	return nil
}

func runPlans(catalogue goingapi.Catalogue, r0 *recorder, seedFile, casesFile string, tries, workers int) {
	raw, err := os.ReadFile(seedFile)
	if err != nil {
		panic(err)
	}
	var board seedBoard
	if err := json.Unmarshal(raw, &board); err != nil {
		panic(err)
	}
	raw, err = os.ReadFile(casesFile)
	if err != nil {
		panic(err)
	}
	var cases []planCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		panic(err)
	}
	now, _ := time.Parse(time.RFC3339, board.Now)
	type job struct {
		c   planCase
		try int
	}
	jobs := make(chan job)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				s := &planSource{recorder: &recorder{decider: r0.decider, edits: r0.edits}, board: &board}
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
				outcome, err := changeplan.PlanChosen(ctx, s, changeplan.Request{Words: j.c.Words, Issue: j.c.Issue, Project: j.c.Project, Path: j.c.Path,
					Person: "ana@example.com", Now: now}, catalogue)
				cancel()
				var got string
				switch {
				case err != nil:
					got = "ERROR " + err.Error()
				case outcome.Question != "":
					got = "ASK " + outcome.Question
				case outcome.Proposal != nil:
					var rows []string
					for _, change := range outcome.Proposal.Changes {
						rows = append(rows, string(change.Arguments))
					}
					got = "PLAN " + strings.Join(rows, " | ")
				default:
					got = "NOTHING"
				}
				var odds []string
				for _, c := range s.calls {
					for id, a := range c.Answers {
						if strings.HasPrefix(id, "op:") || strings.HasPrefix(id, "word:") || strings.HasPrefix(id, "add:") {
							odds = append(odds, fmt.Sprintf("%s=%s/%.2f/%.2f", id, a.Choice, a.Confidence, a.Noul))
						}
					}
				}
				slices.Sort(odds)
				mu.Lock()
				fmt.Printf("%s\t%d\t%s\t%s\treads=%v\n", j.c.ID, j.try, got, strings.Join(odds, " "), s.reads)
				mu.Unlock()
			}
		}()
	}
	for _, c := range cases {
		for try := range tries {
			jobs <- job{c, try}
		}
	}
	close(jobs)
	wg.Wait()
}
