# daemon-types: what I found before the task starts (2 January, at the callers' head 1312523ae3)

- Recorded answers that a test of the daemon reads from a shared place already: packages/contracts/fixtures/no_route_answers.json (answerloop/recorded_answers_test.go). The same form fits: an Envoy test records the answers of the tour's steps (testserver.TourSteps) for the daemon's routes, and refuses a stale file; the daemon's test decodes each strictly.
- Strict means DisallowUnknownFields and a second encode that equals the recorded answer, or a member that the type lacks a pointer for goes unseen.
- Below: each call of packages/daemon/internal/dispatch, the type of its answer on the server, and its body. What is no package of dispatchwire (report, legion, issues, documents, github, posts, projects) has no type for the daemon yet.

```
GET /api/v2/issues/{key}                                                 core.RouteShape{Status: http.StatusOK, Response: apiissues.IssueReadV2{}}, | 
GET /api/v2/issues                                                       core.RouteShape{Status: http.StatusOK, Response: IssueListPageV2{}}, | 
GET /api/v2/issues/{key}/events                                          core.RouteShape{Status: http.StatusOK, Response: core.Page[core.ScopedEvent]{}}, | 
GET /api/v2/issues/{key}/artifacts                                       core.RouteShape{ | OutsideSchemaText{}}},
POST /api/v2/issues/{key}/artifacts                                      core.RouteShape{ | routing.RequestBody{Kind: routing.BodyUpload, Type: documentkit.JsonArtifactUpload{}},
PATCH /api/v2/issues/{key}                                               core.RouteShape{ | routing.RequestBody{Kind: routing.BodyJSON, Type: PatchIssueV2Input{}},
DELETE /api/v2/issues/{key}/claim                                        core.RouteShape{Status: http.StatusOK, Response: core.ClaimAnswer{}, Refusals: v2ClaimRefusals}, | routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
PUT /api/v2/issues/{key}/role-holder-session-set                         core.RouteShape{Status: http.StatusOK, Response: legionkit.IssueRoleHolderSet{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: legionkit.IssueRoleHolderSetInput{}},
GET /api/v2/issues/{key}/runs                                            core.RouteShape{Status: http.StatusOK, Response: IssueRuns{}}, | 
PUT /api/v2/issues/{key}/steps/{id}                                      core.RouteShape{Status: http.StatusOK, Response: model.StepRecord{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: stepWriteInput{}},
PUT /api/v2/issues/{key}/steps/{id}/rating                               core.RouteShape{Status: http.StatusOK, Response: model.StepRecord{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: stepRatingInput{}},
PUT /api/v2/issues/{key}/steps/{id}/experiment                           core.RouteShape{Status: http.StatusOK, Response: model.StepRecord{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: stepExperimentInput{}},
PUT /api/v2/issues/{key}/steps/{id}/commit-set                           core.RouteShape{Status: http.StatusOK, Response: model.StepRecord{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: stepCommitsInput{}},
GET /api/v2/issues/{key}/steps                                           core.RouteShape{Status: http.StatusOK, Response: core.Page[model.StepRecord]{}}, | 
PUT /api/v2/issues/{key}/plans/{id}                                      core.RouteShape{Status: http.StatusOK, Response: model.PlanRecord{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: core.PlanRecordInput{}},
GET /api/v2/issues/{key}/close                                           core.RouteShape{Status: http.StatusOK, Response: issueCloseState{}}, | 
POST /api/v2/issues/{key}/close                                          core.RouteShape{ | routing.RequestBody{Kind: routing.BodyJSON, Type: core.IssueCloseInput{}},
POST /api/v2/issues/{key}/notice-comments                                core.RouteShape{Status: http.StatusCreated, Response: core.CommentWriteResponse{}, Advice: displaymodel.WriteAdvice{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: noticeCommentInput{}}, BodyLimit: notice
POST /api/v2/issues/{key}/comments                                       core.RouteShape{ | routing.RequestBody{Kind: routing.BodyJSON, Type: core.CommentInput{}},
POST /api/v2/issues/{key}/role-failures                                  core.RouteShape{Status: http.StatusCreated, Response: roleFailureRecorded{}, | routing.RequestBody{Kind: routing.BodyJSON, Type: roleFailureInput{}},
GET /api/v2/issues/{key}/results                                         None | None
GET /api/v2/issues/{key}/pull-requests                                   core.RouteShape{Status: http.StatusOK, Response: pageOfIssuePullRequestV2{}}, | 
GET /api/v2/issues/{key}/workflow                                        core.RouteShape{Status: http.StatusOK, Response: IssueWorkflowRead{}}, | 
PUT /api/v2/issues/{key}/workflow/import                                 core.RouteShape{Status: http.StatusOK, Response: workflowstore.TaskWorkflowImportReceipt{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: workflowstore.TaskWorkflowImport{}},
PUT /api/v2/issues/{key}/workflow/import/continuation                    core.RouteShape{Status: http.StatusOK, Response: workflowstore.TaskContinuationReceipt{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: workflowstore.TaskImportContinuation{}},
POST /api/v2/issues/{key}/workflow/prepared-pull-check                   core.RouteShape{Status: http.StatusOK, Response: preparedPullCheckResult{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: preparedPullCheckInput{}},
POST /api/v2/issues/{key}/tasks/{task}/take                              core.RouteShape{Status: http.StatusOK, Response: report.TaskGrant{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: report.TaskTake{}},
POST /api/v2/issues/{key}/tasks/{task}/release/{operation}               None | None
PUT /api/v2/issues/{key}/waits/{id}                                      None | None
GET /api/v2/issues/{key}/runs/{run}/report                               core.RouteShape{Status: http.StatusOK, Response: core.RunReportRead{}}, | 
GET /api/v2/issues/{key}/runs/{run}/reports/{receipt}                    core.RouteShape{Status: http.StatusOK, Response: core.RunReportRead{}}, NoCommand: "program-only:run-report", | 
PUT /api/v2/issues/{key}/runs/{run}/reports                              core.RouteShape{Status: http.StatusOK, Response: report.Receipt{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: report.Submission{}}, Shape: core.RouteS
PUT /api/v2/issues/{key}/runs/{run}/launches/{number}                    core.RouteShape{Status: http.StatusOK, Response: report.Confirmation{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: report.Binding{}}, BodyLimit: taskTextBo
DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}                 core.RouteShape{Status: http.StatusOK, Response: report.Retirement{}}, | 
PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution          core.RouteShape{Status: http.StatusOK, Response: report.LaunchExecutionReceipt{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: report.LaunchExecution{}}, Shape: core.R
PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}        core.RouteShape{Status: http.StatusOK, Response: report.Receipt{}}, | 
PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}             core.RouteShape{Status: http.StatusOK, Response: report.Receipt{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: runReportReturnInput{}}, Shape: core.Rou
GET /api/v2/events                                                       core.RouteShape{Status: http.StatusOK, Response: core.LogPage[model.Event]{}}, | 
GET /api/v2/comments/{id}                                                core.RouteShape{Status: http.StatusOK, Response: commentReadV2{}}, | 
POST /api/v2/comments/{id}/replies                                       core.RouteShape{ | core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: CommentReplyInput{}},
POST /api/v2/comments/{id}/direct-replies                                core.RouteShape{ | core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: DirectReplyInput{}},
GET /api/v2/messages/{id}                                                core.RouteShape{Status: http.StatusOK, Response: messageReadV2{}}, | 
POST /api/v2/messages/{id}/replies                                       core.RouteShape{ | routing.RequestBody{Kind: routing.BodyJSON, Type: MessageReplyInput{}},
GET /api/v2/artifacts/{id}                                               core.RouteShape{ | OutsideSchemaText{}}},
GET /api/v2/artifacts/{id}/versions/{n}                                  core.RouteShape{ | 
GET /api/v2/artifacts/{id}/changes                                       core.RouteShape{Status: http.StatusOK, Response: documents.ArtifactChanges{}}, | 
GET /api/v2/artifacts/{id}/reviews                                       core.RouteShape{Status: http.StatusOK, Response: core.Page[documentkit.ArtifactReviewRead]{}}, | 
GET /api/v2/asks/{id}                                                    core.RouteShape{Status: http.StatusOK, Response: displaymodel.AskV2{}}, | 
GET /api/v2/me                                                           core.RouteShape{Status: http.StatusOK, Response: MeV2{}}, | 
GET /api/v2/projects                                                     core.RouteShape{Status: http.StatusOK, Response: core.Page[projectV2]{}}, | 
PATCH /api/v2/projects/{key}                                             core.RouteShape{Status: http.StatusOK, Response: projectV2{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: PatchProjectV2Input{}},
GET /api/v2/projects/{key}/legion/daemon                                 core.RouteShape{ | 
PUT /api/v2/projects/{key}/controller                                    core.RouteShape{Status: http.StatusOK, Response: legionwire.ProjectControllerRecord{}}, | routing.RequestBody{Kind: routing.BodyJSON, Type: core.ProjectControllerInput{}},
POST /api/v2/projects/{key}/legion-outages                               core.RouteShape{ | routing.RequestBody{Kind: routing.BodyJSON, Type: core.LegionOutageInput{}},
GET /api/v2/repositories/{owner}/{repo}/app-installation                 core.RouteShape{Status: http.StatusOK, Response: githubwire.AppInstallationResponse{}}, | 
```
