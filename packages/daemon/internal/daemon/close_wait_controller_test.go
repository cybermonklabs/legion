package daemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type closeWaitClock struct{ hourClock }

func (c *closeWaitClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	if d == tasksRigLoadSettle {
		return time.AfterFunc(d, f)
	}
	return c.hourClock.AfterFunc(d, f)
}

type closeWaitPods struct{ *releaseRuntime }

func (p closeWaitPods) IssueSandbox(issue string) (string, bool) {
	uid, read := p.IssuePod(issue)
	return uid, read && uid != ""
}

func (p closeWaitPods) ReleaseIssue(ctx context.Context, issue, pod string, authorize func(context.Context) (bool, error), writing func(context.Context) error) (bool, error) {
	released, err := p.releaseRuntime.ReleaseIssue(ctx, issue, pod, authorize, writing)
	if released {
		p.ScriptIssuePod(issue, "")
	}
	return released, err
}

func onlyEndsOf(payload, issue string) bool {
	var message record.WorkerEvent
	if json.Unmarshal([]byte(payload), &message) != nil {
		return false
	}
	ends := 0
	for _, event := range message.Events {
		if event.Issue != issue {
			continue
		}
		if event.Kind != workerevent.End {
			return false
		}
		ends++
	}
	return ends > 0
}
