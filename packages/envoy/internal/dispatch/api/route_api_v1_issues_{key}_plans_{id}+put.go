package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
<<<<<<< HEAD
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/plans/{id}",
	Auth:    authAny,
	Description: "Write the plan for one generation of the issue. The Legion daemon writes its plan at the start of work " +
		"and again at each version it takes. The source is owner, with artifact_id and version, or default, with neither. " +
		"Each task has a unique id, steps (role or role:key, with + between joined steps), and optional block_id, needs and attesters. " +
		"block_id distinguishes different occurrences of the same task slug. Needs name other task ids. Attesters name {task, place}, " +
		"where place starts at 1. An empty list means none; an omitted needs or attesters list reads back as null. " +
		"A newer version replaces the plan; a write of the same version can fill missing attesters and block identities without overwriting held values. " +
		"A default plan counts as version 0. The first write sets the generation. An unchanged write appends nothing. " +
		"The actor must be session legion-daemon:<PROJECT> of the issue's project, or a broker-proven session legion-daemon:<P> " +
		"of another project with legion-status. A credential with no proven session and no person may name the issue project's daemon. " +
		"A person or a broker session without legion-status cannot write (403 STEP_WRITER). " +
		"Returns the stored plan with 200, including for a closed issue, and appends no issue event. " +
		"Invalid fields, unknown needs or attesters, duplicate attesters and attester places below 1 return 400 PLAN_INPUT. " +
		"A plan id already used on another issue returns 409 PLAN_OTHER_ISSUE. An unknown issue returns 404 ISSUE_NOT_FOUND.",
	Handler:    (*server).putIssuePlan,
	Successor:  successorIs(http.MethodPut, "/issues/{key}/plans/{id}"),
	WriteClass: scopeProject,
	ID:         &idRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
||||||| merged common ancestors
	Method:      http.MethodPut,
	Pattern:     "/api/v1/issues/{key}/plans/{id}",
	Auth:        authAny,
	Description: "Write the plan one run of the issue ran from {actor, generation, source, artifact_id?, version?, tasks: [{id, steps, needs?, attesters?}]}: the Legion daemon writes it under the uuid it derives for the run's plan, when the run's work starts and again at each later version of the owner's plan that Legion takes. source is owner, with the document artifact_id and the version of it Legion took, or default, the default steps of an issue whose owner gave no plan or whose experiment's group takes none from its owner, with neither; each task's id is unique in the plan, its steps are each a role or role:key, or such steps joined by + that run together (tester+reviewer), each step at a place of its own, the role one a step record's role takes, since each run of the step is a record of that role, and its needs are the ids of the tasks of the plan it needs, [] for none; a task written with no needs, as a daemon of the release before writes it, records them as not recorded, and the answer and the steps read give them as null. A Dispatch of the release before ignores needs, so a plan written to it also records them as not recorded. A task's attesters are the steps of the plan that attest its work, each {task, place}, the attesting task and the step's place in it from 1, [] for none required; a task written with no attesters records them as not recorded, and the answer gives them as null. source, artifact_id, version and tasks are one fact: a write whose version is above the one the plan holds replaces all four, and so does a write at that version whose tasks carry attesters where none of the plan's tasks carries any; every other write leaves them, a default plan counting as version 0, so a write that arrives late, twice or out of order changes nothing. The generation is the first write's. The actor must be session legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise). A bearer caller names its own session, so a caller whose credential proves no session and acts for no person, such as the shared token, can name the session of the issue's project's daemon; a credential that acts for a person, a sign-in, a personal agent token or a broker token that holds person, is 403 STEP_WRITER whatever session it names. A broker token that proves the session of the issue's project's daemon writes only while it holds legion-status. A closed issue takes it, and no write appends an issue event. Answers 200 with the plan as it stands after the write {id, issue, generation, source, artifact_id, version, tasks}. A value outside its form, a need or an attester that names no task of the plan, an attester's place below 1 and an attester named twice among them, is 400 PLAN_INPUT naming the field, a step whose role a step record refuses naming the step and its role, an id whose plan is another issue's 409 PLAN_OTHER_ISSUE, and an issue Dispatch does not know 404 ISSUE_NOT_FOUND.",
	Handler:     (*server).putIssuePlan,
	Successor:   successorIs(http.MethodPut, "/issues/{key}/plans/{id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
=======
	Method:      http.MethodPut,
	Pattern:     "/api/v1/issues/{key}/plans/{id}",
	Auth:        authAny,
	Description: "Write the plan one run of the issue ran from {actor, generation, source, artifact_id?, version?, tasks: [{id, steps, needs?, attesters?}]}: the Legion daemon writes it under the uuid it derives for the run's plan, when the run's work starts and again at each later version of the owner's plan that Legion takes. source is owner, with the document artifact_id and the version of it Legion took, or default, the default steps of an issue whose owner gave no plan or whose experiment's group takes none from its owner, with neither; each task's id is unique in the plan, its steps are each a role or role:key, or such steps joined by + that run together (tester+reviewer), each step at a place of its own, the role one a step record's role takes, since each run of the step is a record of that role, and its needs are the ids of the tasks of the plan it needs, [] for none; a task written with no needs, as a daemon of the release before writes it, records them as not recorded, and the answer and the steps read give them as null. A Dispatch of the release before ignores needs, so a plan written to it also records them as not recorded. A task's attesters are the steps of the plan that attest its work, each {task, place}, the attesting task and the step's place in it from 1, [] for none required; a task written with no attesters records them as not recorded, and the answer gives them as null. source, artifact_id, version and tasks are one fact: a write whose version is above the one the plan holds replaces all four, and so does a write at that version whose tasks carry attesters where none of the plan's tasks carries any; every other write leaves them, a default plan counting as version 0, so a write that arrives late, twice or out of order changes nothing. The generation is the first write's. The actor must be session legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise). A bearer caller names its own session, so a caller whose credential proves no session and acts for no person, such as the shared token, can name the session of the issue's project's daemon; a credential that acts for a person, a sign-in, a personal agent token or a broker token that holds person, is 403 STEP_WRITER whatever session it names. A broker token that proves the session of the issue's project's daemon writes only while it holds legion-status. " + planEventText + " Answers 200 with the plan as it stands after the write {id, issue, generation, source, artifact_id, version, tasks}. A value outside its form, a need or an attester that names no task of the plan, an attester's place below 1 and an attester named twice among them, is 400 PLAN_INPUT naming the field, a step whose role a step record refuses naming the step and its role, an id whose plan is another issue's 409 PLAN_OTHER_ISSUE, and an issue Dispatch does not know 404 ISSUE_NOT_FOUND.",
	Handler:     (*server).putIssuePlan,
	Successor:   successorIs(http.MethodPut, "/issues/{key}/plans/{id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	Shape: routeShape{
		Status: http.StatusOK, Response: model.PlanRecord{}, Request: planRecordInput{},
	},
})
