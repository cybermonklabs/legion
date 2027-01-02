# What goes with the cases

Read at `c49a7e21e661`, the mount (#21389), and at main `f6e78649184`. Nothing is deleted, compiled or run yet. The paths are below `packages/envoy/internal/dispatch/` unless they start with another folder.

The list comes from three pull requests, taken out on paper with the newest first: #21661, #21027, #19807. Six files were written or moved after them and are in the list too. 46 conflicts remain for the hand, so some lines below can change when the code is deleted.

## Proof that nothing has a case

- No row states one. Outside tests, a search for `Cases:`, `DryRun:` and for a later assignment to `Cases`, `DryRun` or `By` finds only other structs of the same field names and the machinery itself. The result is the same at the mount and at main.
- No published operation has one. The server writes `x-cases` for each row with cases, and `dispatch openapi --check` holds the files to the table. 0 of the 573 path files have `x-cases`, at the mount and at main.
- An operation has no field for one. The form of an operation has none of the words `Cases`, `DryRun`, `CaseChoice`.
- Not done yet: the compiler. Once `RouteRow` has no field `Cases`, a row that states one does not compile. That is the strongest proof, and it comes with the deletion.

## Marks

- **form**: the form of an operation (#21792) changes the file too. No file of the deletion has this mark. The only common file is `platform/routing/policy.go`, and its lines stay. The example in plain Huma adds three new files and changes none.
- **mount**: the mount (#21389) changes the file too: 25 files. They are the reason to wait for the next head.

The marks are for today's heads. I make them again on the next head.

## INFRA-10465

They dropped their change of `withMountedRoute`, so its four calls are free for part 4. Two calls go with `api/route_switch.go` (lines 134 and 149). Two stay: `api/server.go:841` does not change, and in `api/reference_reads.go:45` only the argument `s.answers(route)` becomes `s.routeLayers(route)`.

Two other changes of theirs touch `api/route_switch.go`. Both concern part 4 alone.

- Step 2b (`legion/INFRA-10465-shared-refusals`, `b9f938be36bd`) changes one line in `choose()`, and adds tests of a route with cases. The line and the tests go with the machinery.
- The strict form (`servedSwitchKey`, `membersOfCases`) comes later. They take it out themselves when they join our change.

## Four pull requests, in this order

The limit is about 60 files for each. A file stands in the part that changes it first; some files of part 1 change again in parts 2 and 3. The made-up cases go first, because a walk over the plain table would meet their addresses, which state no rule of their own. The machinery goes last, when nobody asks for it. I have not compiled the parts one by one.

## Part 1: the made-up cases, and the tests of the helpers for cases

32 files and 25 empty files that name a test.

- changed `api/apitest/testserver/as_of_equality.go`: asks for `ReadsAt`, `MadeUpAsOfRow`, `AnsweringRoutes`, `CalledAddress`
- changed `api/apitest/testserver/as_of_routes.go`: asks for `AtPublicAddress`, `MadeUpRoutes`, `AnsweringRoutes`, `HasCases`
- deleted `api/apitest/testserver/made_up_cases.go`: whole: the two made-up addresses
- **mount** changed `api/apitest/testserver/routes_v2_tour.go`: asks for `BesideRows`, `AtPublicAddress`, `MadeUp`
- changed `api/tests/artifacts/approve_only_token_test.go`: asks for `RoutesAndEntries`, `OnlyACaseOf`, `BesideRows`, `AtPublicAddress`
- changed `api/tests/artifacts/version_block_ids_test.go`: asks for `RoutesAndEntries`, `OnlyACaseOf`
- changed `api/tests/checks/results_token_test.go`: asks for `WithRows`
- changed `api/tests/documents/every_document_route_admitted_test.go`: asks for `AtPublicAddress`, `OnlyACaseOf`, `BesideRows`, `RoutesAndEntries`
- changed `api/tests/issues/issue_key_census_test.go`: asks for `MadeUp`, `RoutesAndEntries`, `OnlyACaseOf`
- changed `api/tests/rest/login_check_test.go`: asks for `BesideRows`, `MadeUpRows`, `MadeUpRoutes`, `RoutesAndEntries`
- changed `api/tests/rest/paged_lists_test.go`: the made-up list with cases, and one question to `HasCases` (written after the switch)
- changed `api/tests/rest/policy_hooks_test.go`: asks for `Entries`, `SwitchReads`, `MadeUpRows`, `EntriesOfCases`
- deleted `api/tests/routes/as_of_cases_test.go`: whole: a test of cases
- changed `api/tests/routes/as_of_equality_test.go`: asks for `ReadsAt`, `MadeUpAsOfRow`
- changed `api/tests/routes/as_of_token_test.go`: asks for `MadeUpReadingOfAnIssue`, `MadeUpAsOfRow`, `ReadsAt`, `RoutesAndEntries`
- changed `api/tests/routes/internal_calls_test.go`: asks for `made-up-workflows`, `RoutesAndEntries`, `MadeUpRows`, `HasCases`
- deleted `api/tests/routes/keyed_write_cases_test.go`: whole: a test of cases
- deleted `api/tests/routes/listed_hold_row_test.go`: whole: a test of cases
- changed `api/tests/routes/no_reach_test.go`: asks for `AtPublicAddress`, `OnlyACaseOf`, `BesideRows`, `RoutesAndEntries`
- changed `api/tests/routes/read_class_drive_test.go`: asks for `RoutesAndEntries`, `MadeUpDrives`, `DriveAt`
- deleted `api/tests/routes/request_case_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_callers_cases_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_callers_codes_test.go`: whole: a test of cases
- changed `api/tests/routes/routes_table_auth_cells_test.go`: asks for `MadeUpRows`, `RoutesAndEntries`
- changed `api/tests/routes/stream_caller_test.go`: asks for `OnlyACaseOf`, `RoutesAndEntries`
- changed `api/tests/routes/v2_declared_refusals_hooks_test.go`: asks for `MadeUp`
- changed `api/tests/sight/lost_project_test.go`: asks for `MadeUpRoutes`, `RoutesAndEntries`, `ChainOf`, `AtPublicAddress`
- changed `api/tests/sight/ownerless_comment_walk_test.go`: asks for `RoutesAndEntries`, `OnlyACaseOf`
- changed `api/tests/sight/private_project_sweep_test.go`: asks for `RoutesAndEntries`, `VisitsOfEntries`, `BesideRows`, `MadeUpRows`
- **mount** changed `apptest/BUILD.bazel`: the entry of a deleted file or import
- changed `apptest/callerfixture/route_callers_shared.go`: asks for `CallerMountName`, `MadeUp`, `CallerMountsOf`
- **mount** changed `apptest/modules_testhooks.go`: asks for `MadeUpCases`

The empty files: `TestTheIssueKeyCensusReadsAWriteThatOnlyACaseServes`, `TestABorrowedRowIsFoundAmongTheEntriesOfCases`, `TestACallerFragmentNamesTheCaseAlone`, `TestACaptureNamesACaseAndItsDryRun`, `TestACaseAnswersAsItsEntryButForTheNamedCodes`, `TestACaseIsReadInTheVariantsOfItsOwnParameters`, `TestACaseOfAWriteIsSentTheWriteOfItsEntry`, `TestACaseStandsInTheFileOfItsEntry`, `TestADaemonsWriteThatIsACaseIsSentAKeyOfNoIssue`, `TestAMountKeepsWhatItWasDealtOnAnotherServer`, `TestARequestForACaseNamesNothingOfTheStepThatGivesItsCaller`, `TestARequestUnderTheNameOfAnEntryIsNoStray`, `TestAWalkNamesAnIDForTheCaseThatAParameterChooses`, `TestAWalkSendsAWholeNumberOfTheBodyAsANumber`, `TestAWalkSendsTheNameOfTheCaseThatAValueChooses`, `TestAWalkTakesTheIDThatNoPathGivesFromItsRow`, `TestAWalksRequestReachesTheCaseThatTheWalkNames`, `TestAnotherServerAnswersEachCaseOfAnAddress`, `TestCallerPartitionNamesTheCaseWithoutRowsAndTheRowWithoutACaller`, `TestEachCaseOfARouteIsAMountOfTheCallers`, `TestEachCaseOfASecondAddressIsCompared`, `TestTheTableHoldsARestrictedMemberAtAnEntryWithANewName`, `TestTheWalkOfTheKeyedWritesTakesEachCase`, `TestTheWalkStopsWhereItCannotTellTheCaseOfARequest`, `TestAKeyedWriteThatIsACaseLandsOnceThroughARetry`.

## Part 2: the walks in the tests of each domain go over the rows again

33 files and 0 empty files that name a test.

- changed `api/tests/access/agent_origins_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/access/broker_token_approve_test.go`: asks for `AtPublicAddress`, `RoutesAndEntries`
- changed `api/tests/access/caller_introspection_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/access/titles_in_failure_reasons_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/artifacts/unreadable_rows_writes_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/asks/later_post_answers_test.go`: asks for `RoutesAndEntries`, `AtPublicAddress`
- changed `api/tests/delivery/delivery_intents_inventory_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/delivery/deploys_token_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/documents/content_write_routes_hooks_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/documents/content_write_routes_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/going/going_tools_adapter_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/inbox/seen_target_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/issues/display_trees_routes_test.go`: asks for `RoutesAndEntries`, `AnsweringRoutes`, `AtPublicAddress`, `CalledAddress`
- changed `api/tests/issues/issue_answer_replay_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/legion/delegation_json_body_test.go`: asks for `RoutesAndEntries`, `AtPublicAddress`
- changed `api/tests/legion/delegation_policy_test.go`: asks for `AtPublicAddress`, `RoutesAndEntries`
- changed `api/tests/legion/legion_fence_borrowed_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/legion/legion_fence_routes_test.go`: asks for `HasCases`, `Entries`, `RunningInstead`
- changed `api/tests/projects/project_privacy_state_test.go`: asks for `RoutesAndEntries`, `AtPublicAddress`
- changed `api/tests/projects/project_repositories_reader_test.go`: asks for `RoutesAndEntries`, `AtPublicAddress`
- changed `api/tests/rest/json_body_end_rules_test.go`: asks for `ServedWithRows`, `AtPublicAddress`, `RoutesAndEntries`
- changed `api/tests/rest/policy_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/sight/access_cases_world_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/sight/hidden_target_repeats_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/sight/ownerless_comment_guard_test.go`: asks for `AtPublicAddress`, `RoutesAndEntries`
- changed `api/tests/sight/private_project_document_reads_trace_test.go`: asks for `VisitsOfEntries`, `RoutesAndEntries`
- changed `api/tests/sight/private_project_documents_test.go`: asks for `VisitsOfEntries`, `RoutesAndEntries`, `AtPublicAddress`
- changed `api/tests/sight/sight_accounts_test.go`: a helper or a comparison that takes a case
- changed `api/tests/sight/sight_readers_test.go`: a helper or a comparison that takes a case
- changed `api/tests/sight/sight_test.go`: asks for `ServedWithRows`, `VisitsOfEntries`, `RoutesAndEntries`, `AtPublicAddress`
- changed `api/tests/sight/sight_walk_test.go`: asks for `RoutesAndEntries`, `VisitsOfEntries`
- changed `api/tests/writes/judge_dispatch_test.go`: asks for `RoutesAndEntries`, `AtPublicAddress`, `ChainOf`
- changed `api/tests/writes/refusal_fixed_messages_test.go`: asks for `RoutesAndEntries`

## Part 3: the walks in `tests/routes` and the test kits go over the rows again

53 files and 0 empty files that name a test.

- changed `api/apitest/BUILD.bazel`: the entry of a deleted file or import
- changed `api/apitest/read_class_drive.go`: a helper or a comparison that takes a case
- **mount** changed `api/apitest/testserver/BUILD.bazel`: the entry of a deleted file or import
- changed `api/apitest/testserver/auth_gates.go`: asks for `Entries`, `HasCases`
- changed `api/apitest/testserver/broker_token_approve.go`: asks for `RoutesAndEntries`
- changed `api/apitest/testserver/content_write_routes.go`: asks for `ServedWithRows`, `Entries`, `CaseEntry`
- changed `api/apitest/testserver/display_trees_routes.go`: asks for `StoredTextVariants`, `CalledAddress`
- changed `api/apitest/testserver/issue_key_census.go`: asks for `RoutesAndEntries`
- changed `api/apitest/testserver/private_project_sweep.go`: asks for `AtPublicAddress`
- changed `api/apitest/testserver/read_class_drive.go`: a helper or a comparison that takes a case
- **mount** changed `api/apitest/testserver/read_only_token.go`: asks for `AtPublicAddress`
- changed `api/apitest/testserver/request_routes.go`: asks for `Entries`, `AnsweredBy`, `HasCases`
- changed `api/apitest/testserver/results_token.go`: asks for `ServedWithRows`, `CalledAddress`, `Entries`, `RunningInstead`
- changed `api/apitest/testserver/routes_v2_tour_fixtures.go`: a helper or a comparison that takes a case
- changed `api/apitest/testserver/sight_calls.go`: a helper or a comparison that takes a case
- changed `api/apitest/testserver/sight_fixture.go`: asks for `RoutesAndEntries`, `AtPublicAddress`
- changed `api/apitest/testserver/sight_walk.go`: a helper or a comparison that takes a case
- **mount** changed `api/tests/routes/BUILD.bazel`: the entry of a deleted file or import
- changed `api/tests/routes/as_of_routes_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/routes/broker_token_approve_test.go`: asks for `AtPublicAddress`, `RoutesAndEntries`
- changed `api/tests/routes/document_refusals_tour_test.go`: asks for `refusalsAt`
- changed `api/tests/routes/id_prefix_hooks_test.go`: asks for `Entries`, `AtPublicAddress`, `made-up-edit`, `made-up-asks`
- changed `api/tests/routes/keyed_write_walk_test.go`: asks for `CalledAddress`, `RoutesAndEntries`, `CallerMountsOf`, `VisitsOfEntries`
- changed `api/tests/routes/limited_token_grants_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/routes/openapi_serve_test.go`: asks for `RoutesAndEntries`, `AtPublicAddress`
- changed `api/tests/routes/openapi_test.go`: asks for `ServedWithRows`
- changed `api/tests/routes/read_only_token_mounted_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/routes/refusal_cases_test.go`: asks for `Entries`, `refusalsAt`, `CaseEntry`
- changed `api/tests/routes/route_callers_capture_test.go`: asks for `caseName`, `Case`, `CallerMountName`
- changed `api/tests/routes/route_callers_db_test.go`: a helper or a comparison that takes a case
- changed `api/tests/routes/route_callers_parts_test.go`: the names of cases. STAYS: the order of addresses in `TestAKindOfRuleKeepsItsChosenMount`
- changed `api/tests/routes/route_callers_rules_test.go`: a helper or a comparison that takes a case
- changed `api/tests/routes/route_callers_sent_test.go`: a helper or a comparison that takes a case
- changed `api/tests/routes/route_callers_shared_test.go`: a helper or a comparison that takes a case
- changed `api/tests/routes/route_callers_table_test.go`: asks for `Case`, `caseName`, `CallerMountName`
- changed `api/tests/routes/route_callers_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/routes/route_index_test.go`: asks for `Answering()`
- changed `api/tests/routes/route_inventory_test.go`: a helper or a comparison that takes a case
- changed `api/tests/routes/route_layers_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/routes/route_sight_filtered_test.go`: one loop. STAYS: both tests and the list
- changed `api/tests/routes/routes_v2_tour_hooks_test.go`: a helper or a comparison that takes a case
- changed `api/tests/routes/second_addresses_test.go`: asks for `made-up-held`, `caseName`, `CallerMountName`, `AtItsCase`
- changed `api/tests/routes/settings_scope_test.go`: asks for `RoutesAndEntries`
- changed `api/tests/routes/side_by_side_generate_test.go`: asks for `CallerMountsOf`
- changed `api/tests/routes/side_by_side_test.go`: asks for `caseName`
- changed `apptest/callerfixture/BUILD.bazel`: the entry of a deleted file or import
- changed `apptest/callerfixture/route_callers_capture.go`: asks for `AtItsCase`
- deleted `apptest/callerfixture/route_callers_cases.go`: whole: the mounts of cases for the side-by-side run
- changed `apptest/callerfixture/route_callers_db.go`: asks for `Entries`
- changed `apptest/callerfixture/route_callers_requests.go`: asks for `DealCallerRequests`, `ToItsCase`
- changed `apptest/callerfixture/route_callers_world.go`: asks for `ServedBy`, `AtItsCase`
- changed `routes/mounted_paths_test.go`: a helper or a comparison that takes a case
- changed `sidebyside/sidebyside.go`: asks for `Case`

## Part 4: the machinery, its checks at the start and its tests

60 files and 7 empty files that name a test.

- changed `packages/envoy/ARCHITECTURE.md`: the paragraph on one address for several kinds
- changed `api/access/sight.go`: `CalledAddress`
- changed `api/access/storable_text.go`: the exported name of `unstorableParameter`
- deleted `api/apitest/testserver/route_switch.go`: whole: the request for a case, `OnlyACaseOf`, `BesideRows`
- **mount** changed `api/bridge_routes_testhooks.go`: a helper or a comparison that takes a case
- **mount** changed `api/bridge_shared_testhooks.go`: asks for `Entries`, `HasCases`
- **mount** changed `api/core/BUILD.bazel`: two files
- deleted `api/core/body_members.go`: whole: only the switch takes members out of a body
- changed `api/core/decode_v2.go`: `SentQuery`, `WithCutParameters`
- changed `api/core/internal_calls.go`: `CalledAddress`
- changed `api/core/project_scope.go`: `ProjectOfCaller`; `CallerProject` gives the same answer as before the switch
- **mount** changed `api/core/registries.go`: `RouteRef.Entry`
- changed `api/core/requestkit/approve_policy.go`: `CalledAddress`, one loop
- changed `api/core/requestkit/decode_v2.go`: `Case`, `SwitchReads` of the decoder
- changed `api/core/requestkit/project_repositories.go`: `DecidesServiceTokens`
- **mount** changed `api/core/requestkit/routes_versions.go`: `MountCases` and the two questions before it
- changed `api/core/requestkit/v2_index.go`: `AuthForAPI`, `ScopesForAPI`
- deleted `api/core/route_cases.go`: whole: `Cases`, `CaseChoice`, `CaseEntry`, `MountCases`, `RoutesAndEntries`, `AnsweringRoutes`
- **mount** changed `api/core/routes_versions.go`: the fields `By`, `Cases`, `DryRun`, `Entries`, `Called`, `SwitchReads`
- **mount** changed `api/core/server.go`: the lists of service accounts of each case, `HoldServiceAccountToEntry`
- changed `api/core/sightkit/project_scope.go`: `ProjectOfCaller` (the code moved here after the switch)
- changed `api/core/sightkit_names.go`: its name
- changed `api/core/wirekit/decode_v2.go`: `SentQuery`, `WithCutParameters` (the code moved here after the switch)
- changed `api/core/wirekit_names.go`: the two names of them
- changed `api/issues/lists/issue_list_continuation.go`: `SentQuery` is the query of the request again
- changed `api/kept_refusal_replay.go`: two loops over cases
- **mount** changed `api/module_routes.go`: the registries as a parameter
- **mount** changed `api/openapi.go`: `caseExtensions` and one loop. STAYS: a rule with `Anyone` is not printed
- changed `api/openapi_document.go`: `codesOf` is `operationCodes` again
- **mount** changed `api/reference_reads.go`: `s.answers(route)` is `s.routeLayers(route)` again. INFRA-10465: the fourth call of `withMountedRoute` is this same line
- changed `api/route_declarations.go`: the questions to each case
- changed `api/route_policy.go`: `codesOf`, and the code that only an entry has
- deleted `api/route_switch.go`: whole: the choice of a case at the door. INFRA-10465: two of the four calls of `withMountedRoute` stand here
- deleted `api/route_switch_faults.go`: whole: the checks at the start for cases, and the comparison of two rows of one name
- deleted `api/route_switch_policy.go`: whole: `x-cases` in the document, the codes of the cases
- **mount** changed `api/routes_table.go`: the loops over cases are loops over routes again
- **mount** changed `api/server.go`: `answers`, the credential column of the layer table, `caseFaults`, the second form of two gates. INFRA-10465: the third call of `withMountedRoute` is here; its line does not change
- deleted `api/tests/rest/late_body_switch_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_switch_callers_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_switch_entry_faults_test.go`: whole: a test of cases
- **mount** deleted `api/tests/routes/route_switch_faults_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_switch_fields_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_switch_lookup_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_switch_refusals_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_switch_shapes_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_switch_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_switch_times_test.go`: whole: a test of cases
- deleted `api/tests/routes/route_switch_tries_test.go`: whole: a test of cases
- deleted `api/tests/writes/judge_switch_test.go`: whole: a test of cases
- changed `api/usecases/authorities_v2.go`: `CalledAddress`. STAYS: `fieldsWithoutRight` and the rule on `Anyone`
- changed `api/usecases/decode_v2.go`: the refusals of a name that only the switch reads
- changed `api/usecases/list_page.go`: `SentQuery` is the decoded query of the request (written after the switch)
- **mount** changed `api/usecases/project_scope.go`: `HeldToItsProject`, `CalledAddress`
- changed `api/usecases/route_callers.go`: `CalledAddress`
- **mount** changed `app/BUILD.bazel`: the entry of a deleted file or import
- changed `app/absent_fields_test.go`: `Answering`. STAYS: the one flag for `-update`
- **mount** changed `app/compose.go`: `Answering`; each fault names its route again
- **mount** deleted `app/compose_testhooks.go`: whole: only the two tests of cases in `modules_test.go` use it
- **mount** changed `app/modules_test.go`: two tests of a route with cases
- **mount** deleted `app/table_testhooks.go`: the module list over other registries: only the made-up cases and the tests of the switch ask for it

The empty files: `TestAnEntryIsJudgedAsAnyOtherRoute`, `TestTheCompositionTakesARouteWithCases`, `TestTheDocumentOfTheAPINamesEachTryWithARuleOfItsOwn`, `TestTheServerStartsWithARouteMadeOfServedRows`, `TestTheServerStartsWithCasesBelowTheAddressOfAThing`, `TestTheServerStartsWithNoRouteWhoseCasesAreInDoubt`, `TestTheServerStartsWithNoRouteWhoseEntriesReadAnotherRequest`.

## What stays, as it is today

- `CONTRIBUTING.md`: the sentence on `no_database_test` is right without cases
- **form** `platform/routing/policy.go`: `AuthorityRule.Anyone` and `AnyoneChanges` are about a field of a body
- `api/access/route_api_v2_projects_{key}+patch.go`: its `AnyoneChanges` line
- `api/asks/route_api_v2_asks_{id}+patch.go`: its `AnyoneChanges` line
- `api/tests/sight/authorities_v2_test.go`: the test of the check of each field of a PATCH
- `api/tests/rest/decode_v2_test.go`: the same check, and its message
- `api/tests/routes/v2_route_folders_test.go`: how it finds the root of a folder name in braces
