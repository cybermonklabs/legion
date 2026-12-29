package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/legion/fence", Caller: callerRule{Kind: callerFenceRaiser},
		Sight: sightPath,
		Description: "Raise the Legion fence of the project its path names to the body's {epoch}, a whole number from 1 " +
			"(400 FENCE_INPUT otherwise): a new leader of the project's Legion daemon raises it to its own epoch before " +
			"its first write. Only that daemon raises it, with a credential that proves the session " +
			"legion-daemon:{key}, holds the legion-status scope and does not hold person; any other caller that the " +
			"outer layers let through is 403 FENCE_WRITER before its Idempotency-Key is looked up, and the fence stays. " +
			"An epoch at or below the fence " +
			"changes nothing and answers the fence at once. A higher epoch returns once every transaction of the " +
			"project that passed its check under an older epoch has committed or rolled back, and answers the fence " +
			"as it leaves it, {project, epoch, raised_at, raised_by}. 503 FENCE_BUSY with Retry-After: 1 where that " +
			"wait, or its wait for a server process's registration, passed 5 s, and 503 FENCE_NOT_CHECKED with Retry-After: 30, naming each process, while a server " +
			"process of a build that does not check the fence may still serve: neither changes the fence, and a " +
			"repeat under the same Idempotency-Key runs again. A raise of one project moves no other project's fence. " +
			"A daemon write uses a credential that proves legion-daemon:<project>, or proves another session and " +
			"names that daemon in act. Every such write other than a raise carries Legion-Epoch: <project>/<epoch>, " +
			"which Dispatch compares with the acting daemon's fence before the write has any " +
			"effect and again before each of its transactions that wrote commits: 409 STALE_EPOCH below it, or with none once " +
			"it is above 0; 409 EPOCH_NOT_RAISED above it; 400 EPOCH_INPUT for one that does not parse or that names " +
			"another project. A borrowed token cannot raise the fence. The record of the subject session's person " +
			"is part of a borrowed write and is stored after the first check, in its own fenced transaction; " +
			"if the broker's answer expired during that record, Dispatch asks again before admitting content. " +
			"A raise after the record commits leaves it and refuses later content. The daemon's own session " +
			"record keeps its existing order before the fence.",
		Handler:     s.putLegionFence,
		GoingExempt: "the project's Legion daemon raises its own fence, which no agent's command does",
		Resource:    "fence", Kind: kindSingleton,
		Body:  requestBody{Kind: bodyJSON, Type: putLegionFenceInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: legionFenceAnswer{}},
		Scope: scopeProject, ProjectOf: projectPathProject,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.FenceRaisedByAnother, Code: apicode.FenceWriter},
			{Condition: apicode.FenceEpochInvalid, Code: apicode.FenceInput},
			{Condition: apicode.FenceGateHeld, Code: apicode.FenceBusy},
			{Condition: apicode.FenceUncheckedBuildServes, Code: apicode.FenceNotChecked},
		},
	}
})
