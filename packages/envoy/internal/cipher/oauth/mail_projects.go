package oauth

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

type mailProjectsKey struct{}

// WithMailProjects asks introspection for the listener's effective projects and their check time.
// The API applies it only to a listener that explicitly requests this answer form.
func WithMailProjects(ctx context.Context) context.Context {
	return context.WithValue(ctx, mailProjectsKey{}, true)
}

func wantsMailProjects(ctx context.Context) bool {
	asked, _ := ctx.Value(mailProjectsKey{}).(bool)
	return asked
}

type mailProjectKey struct {
	person, project string
}

type mailProjectAnswer struct {
	removed bool
	asked   time.Time
	current bool
}

func (p *Provider) mailProjects(ctx context.Context, answers []IntrospectionResult) {
	if !wantsMailProjects(ctx) {
		return
	}
	keys := make(map[mailProjectKey]int)
	var distinct []mailProjectKey
	for i := range answers {
		answer := &answers[i].Answer
		if answers[i].Err != nil || !answer.Active || answer.ProjectScope == "" {
			continue
		}
		answer.IssuedProjects = append([]string{}, answer.Projects...)
		if answer.Person == "" {
			continue
		}
		for _, project := range answer.Projects {
			key := mailProjectKey{person: record.CanonicalLogin(answer.Person), project: project}
			if _, found := keys[key]; !found {
				keys[key] = len(distinct)
				distinct = append(distinct, key)
			}
		}
	}
	verdicts := make([]mailProjectAnswer, len(distinct))
	var access projectaccess.Access
	if len(distinct) != 0 {
		access, _, _ = p.dispatch(ctx)
	}
	if access != nil {
		read, cancel := projectaccess.ReadContext(ctx, time.Second, exchangeReadReserve)
		defer cancel()
		settle := func(i int, answer projectaccess.Answer, err error, current bool) {
			var missing *projectaccess.ProjectNotFoundError
			switch {
			case errors.As(err, &missing):
				verdicts[i] = mailProjectAnswer{removed: true, asked: missing.AskedAt, current: current}
			case err == nil:
				verdicts[i] = mailProjectAnswer{removed: !answer.Visible, asked: answer.AskedAt, current: current}
			}
		}
		stored, cancelStored := context.WithTimeout(read, 250*time.Millisecond)
		var kept errgroup.Group
		kept.SetLimit(4)
		for i, key := range distinct {
			kept.Go(func() error {
				answer, err := projectaccess.KeptMailAccess(stored, access, key.project, key.person)
				settle(i, answer, err, false)
				return nil
			})
		}
		_ = kept.Wait()
		cancelStored()
		var checking errgroup.Group
		checking.SetLimit(4)
		for i, key := range distinct {
			checking.Go(func() error {
				if read.Err() == nil {
					answer, checked, err := projectaccess.LiveMailAccess(read, access, key.project, key.person)
					settle(i, answer, err, checked)
				}
				return nil
			})
		}
		_ = checking.Wait()
	}
	now := p.validityNow()
	for i := range answers {
		answer := &answers[i].Answer
		if answer.IssuedProjects == nil {
			continue
		}
		effective := make([]string, 0, len(answer.IssuedProjects))
		var oldest time.Time
		unknown := false
		for _, project := range answer.IssuedProjects {
			if answer.Person != "" {
				verdict := verdicts[keys[mailProjectKey{person: record.CanonicalLogin(answer.Person), project: project}]]
				if verdict.removed && !verdict.current && !verdict.asked.After(answers[i].authorizedAt.Add(time.Minute)) {
					verdict.removed, verdict.asked = false, time.Time{}
				}
				if verdict.asked.IsZero() {
					unknown = true
				} else if oldest.IsZero() || verdict.asked.Before(oldest) {
					oldest = verdict.asked
				}
				if verdict.removed {
					continue
				}
			}
			effective = append(effective, project)
		}
		answer.Projects = effective
		if answer.Person == "" || len(answer.IssuedProjects) == 0 {
			oldest = now
		}
		if !unknown {
			answer.ProjectsCheckedAt = oldest.UnixMilli()
		}
	}
}
