package eval

import (
	"encoding/base64"
	"fmt"
	"strings"
	"time"
)

// Generated is a project's issues written as a rule, so that a seed of more than a thousand
// issues is a few lines of JSON. Issue n of Count, counted from 1, has the key <Project>-n, is
// created EveryMinutes after the one before it from FirstCreated, and takes the nth entry of
// Titles, Statuses, Assignees, Labels and Priorities in turn. A done issue closes ClosedAfterHours
// after it was created. Issue n is claimed where n divides by ClaimEvery and its status is
// in_progress, by the sessions of ClaimSessions in turn, and is blocked by issue n-1 where n
// divides by BlocksEvery.
type Generated struct {
	Project          string     `json:"project"`
	Count            int        `json:"count"`
	FirstCreated     time.Time  `json:"first_created"`
	EveryMinutes     int        `json:"every_minutes"`
	Titles           []string   `json:"titles"`
	Statuses         []string   `json:"statuses"`
	ClosedAfterHours int        `json:"closed_after_hours"`
	Assignees        []string   `json:"assignees"`
	Labels           [][]string `json:"labels"`
	Priorities       []int      `json:"priorities"`
	ClaimEvery       int        `json:"claim_every"`
	ClaimSessions    []string   `json:"claim_sessions"`
	BlocksEvery      int        `json:"blocks_every"`
}

// Thread is an issue's older comments written as a rule, so that a thread of more than two hundred
// comments is a few lines of JSON. Comment n of Count, counted from 1, is written EveryMinutes
// after the one before it from First, by the authors of Authors in turn, and its body is BodyForm
// with n in place of its one %d. The comments the seed lists itself are the newer ones, and they
// hold what the thread's question asks for.
type Thread struct {
	Issue        string    `json:"issue"`
	IDPrefix     string    `json:"id_prefix"`
	Count        int       `json:"count"`
	First        time.Time `json:"first"`
	EveryMinutes int       `json:"every_minutes"`
	Authors      []string  `json:"authors"`
	BodyForm     string    `json:"body_form"`
}

const generatedPriorityNone = -1

func (s *Seed) expand() error {
	for _, rule := range s.Generated {
		issues, links, err := rule.issues()
		if err != nil {
			return err
		}
		s.Issues = append(s.Issues, issues...)
		s.Links = append(s.Links, links...)
	}
	for _, thread := range s.Threads {
		comments, err := thread.comments()
		if err != nil {
			return err
		}
		s.Comments = append(s.Comments, comments...)
	}
	for at, artifact := range s.Artifacts {
		body, err := artifact.body()
		if err != nil {
			return err
		}
		s.Artifacts[at].Body, s.Artifacts[at].Encoding, s.Artifacts[at].Repeat = body, "", 0
	}
	return nil
}

func (g Generated) issues() ([]Issue, []Link, error) {
	if g.Project == "" || g.Count <= 0 || g.EveryMinutes <= 0 || g.FirstCreated.IsZero() {
		return nil, nil, fmt.Errorf("the generated issues of %q need a project, a count, a first time and minutes between them", g.Project)
	}
	if len(g.Titles) == 0 || len(g.Statuses) == 0 || len(g.Assignees) == 0 || len(g.Labels) == 0 || len(g.Priorities) == 0 {
		return nil, nil, fmt.Errorf("the generated issues of %s need titles, statuses, assignees, labels and priorities to take in turn", g.Project)
	}
	issues := make([]Issue, 0, g.Count)
	var links []Link
	claims := 0
	for number := 1; number <= g.Count; number++ {
		at := number - 1
		created := g.FirstCreated.Add(time.Duration(at*g.EveryMinutes) * time.Minute)
		issue := Issue{
			Key:       fmt.Sprintf("%s-%d", g.Project, number),
			Title:     fmt.Sprintf("%s (batch %d)", g.Titles[at%len(g.Titles)], number),
			Status:    g.Statuses[at%len(g.Statuses)],
			Labels:    g.Labels[at%len(g.Labels)],
			CreatedAt: created,
		}
		if assignee := g.Assignees[at%len(g.Assignees)]; assignee != "" {
			issue.Assignee = assignee
		}
		if priority := g.Priorities[at%len(g.Priorities)]; priority != generatedPriorityNone {
			value := priority
			issue.Priority = &value
		}
		if issue.Status == "done" {
			closed := created.Add(time.Duration(g.ClosedAfterHours) * time.Hour)
			issue.ClosedAt = &closed
		}
		if g.ClaimEvery > 0 && number%g.ClaimEvery == 0 && issue.Status == "in_progress" && len(g.ClaimSessions) > 0 {
			issue.Claim = &Claim{Session: g.ClaimSessions[claims%len(g.ClaimSessions)], At: created.Add(time.Hour)}
			claims++
		}
		if g.BlocksEvery > 0 && number%g.BlocksEvery == 0 && number > 1 {
			links = append(links, Link{From: fmt.Sprintf("%s-%d", g.Project, number-1), Kind: LinkBlocks, To: issue.Key})
		}
		issues = append(issues, issue)
	}
	return issues, links, nil
}

func (t Thread) comments() ([]Comment, error) {
	if t.Issue == "" || t.IDPrefix == "" || t.Count <= 0 || t.EveryMinutes <= 0 || t.First.IsZero() || len(t.Authors) == 0 {
		return nil, fmt.Errorf("the thread of %q needs an issue, an id prefix, a count, a first time, minutes between its comments and authors", t.Issue)
	}
	if strings.Count(t.BodyForm, "%d") != 1 {
		return nil, fmt.Errorf("the body form of the thread of %s holds %d times %%d, want one", t.Issue, strings.Count(t.BodyForm, "%d"))
	}
	comments := make([]Comment, 0, t.Count)
	for number := 1; number <= t.Count; number++ {
		at := number - 1
		comments = append(comments, Comment{
			ID:        fmt.Sprintf("%s-%04d", t.IDPrefix, number),
			Owner:     t.Issue,
			Author:    t.Authors[at%len(t.Authors)],
			Body:      fmt.Sprintf(t.BodyForm, number),
			CreatedAt: t.First.Add(time.Duration(at*t.EveryMinutes) * time.Minute),
		})
	}
	return comments, nil
}

func (a Artifact) body() (string, error) {
	body := a.Body
	if a.Encoding == "base64" {
		decoded, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(body), ""))
		if err != nil {
			return "", fmt.Errorf("the body of artifact %s is not base64: %w", a.Slug, err)
		}
		body = string(decoded)
	} else if a.Encoding != "" {
		return "", fmt.Errorf("artifact %s has the encoding %q, which is base64 or nothing", a.Slug, a.Encoding)
	}
	if a.Repeat > 1 {
		body = strings.Repeat(body, a.Repeat)
	}
	return body, nil
}
