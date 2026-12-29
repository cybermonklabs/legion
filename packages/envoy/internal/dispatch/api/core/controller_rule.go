package core

// place of the p0 scope (refuseP0WithoutScope, decidePatchP0, refuseNewChildP0WithoutScope), which

import (
	"context"
	"fmt"
)

const ControllerRoleName = "controller"

func ControllerRole(ctx context.Context, q Queryer, writer IssueWriter, project string) (string, error) {
	matched, err := projectP0ControllerMatches(ctx, q, writer, project)
	if err != nil {
		return "", fmt.Errorf("read the controller of %s: %w", project, err)
	}
	if !matched {
		return "", nil
	}
	return ControllerRoleName, nil
}

const ControllerRuleText = " Where the project's daemon runs under dispatch_token_broker with controller_p0 on, which binds the controller for P0 and settings writes, " +
	"the project's registered Legion controller writes it without the settings scope, on a " +
	"broker credential that proves the controller's session, for its own project alone; a controller replaced " +
	"or cleared before the write commits is refused 403 OAUTH_SCOPE_REQUIRED and nothing is written."
