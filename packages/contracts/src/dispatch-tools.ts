export { dispatchToolSpecs } from "./dispatch-tools/catalogue";
export {
  API_ROUTE_PATTERN,
  ASK_IS_FOR_A_PERSON,
  ASK_WAITS_ON_THE_ASSIGNEE,
  DISPATCH_API_METHODS,
  DISPATCH_ASK_QUESTION_MAX_UNITS,
  DISPATCH_HANDOFF_BODY_MAX,
  DISPATCH_ITEM_BLOCKS,
  DISPATCH_PLANS_DEFAULT_COUNT,
  type DispatchApiMethod,
  type DispatchToolSpec,
  DOC_EDIT_OPS,
  dispatchToolSchema,
  FIRST_CHECK_PREFIX,
  HANDOFF_PHASE_PATTERN,
  HANDOFF_PHASE_RULE_WORDS,
  ISSUE_ROUTE_STATUSES,
  ISSUE_STATUS_OPTIONS,
  ISSUE_UPDATE_PATCH_FIELDS,
  isBareCommentReply,
  isJsonObjectText,
  isSessionMoveRoute,
  issueStatusOptionsOf,
  POINTER_KINDS,
  PROJECT_KEY_RULE,
  READ_MENTIONS_PAGE_LIMIT,
  SEARCH_KIND_DEPTH,
  SEARCH_QUERY_HINT,
  SEARCH_RANKED_WORDS_MAX,
  SEARCH_TOTAL_CAP,
  STEP_ANSWERS_MAX,
  sessionMoveReservationMethod,
  withoutOwnerRule,
} from "./dispatch-tools/shared";
export * from "./dispatch-tools-constants";

//carry:part packages/contracts/src/dispatch-tools/shared.ts
//carry:part packages/contracts/src/dispatch-tools/catalogue.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_ask.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_edit_ask.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_resolve_ask.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_answer.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_resolve_comment.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_reopen_comment.ts
//carry:part packages/contracts/src/dispatch-tools/catalogue.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_followers.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_comment.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_suggest.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_accept_suggestion.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_reject_suggestion.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_edit_comment.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_delete_comment.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_message.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_edit_message.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_delete_message.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_send_to_agent.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_doc_edit.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_doc_read.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_spec_form.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_request_approval.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_plan_approve.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_parent_approve.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_review.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_result.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_deploy.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_deploys.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_merge_bot_shadow.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_merge_bot_staging.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_merge_bot_stop.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_merge_bot_resume.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_merge_bot_stops.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_results.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_artifact.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_artifact_delete.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_artifact_restore.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_artifact_rename.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_read.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_search.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_related.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_config.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_next_issue.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_delivery_rank.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_issues.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_project.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_projects.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_priorities.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_architecture_sync.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_architecture_source.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_spec_source.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_open_asks.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_answers.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_whoami.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_limits.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_api.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_handoff_write.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_handoff_read.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_steps.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_plans.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_inbox.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_requirement.ts
//carry:part packages/contracts/src/dispatch-tools/dispatch_check.ts
//carry:part packages/contracts/src/dispatch-tools/catalogue.ts
