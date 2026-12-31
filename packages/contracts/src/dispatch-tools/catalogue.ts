import { askFollowerWrites, issueFieldWrites } from "../dispatch-route-tools/writes-fields";
import { PRIORITY_SCHEDULING } from "../dispatch-tools-constants";
import { dispatch_accept_suggestion } from "./dispatch_accept_suggestion";
import { dispatch_answer } from "./dispatch_answer";
import { dispatch_answers } from "./dispatch_answers";
import { dispatch_api } from "./dispatch_api";
import { dispatch_architecture_source } from "./dispatch_architecture_source";
import { dispatch_architecture_sync } from "./dispatch_architecture_sync";
import { dispatch_artifact } from "./dispatch_artifact";
import { dispatch_artifact_delete } from "./dispatch_artifact_delete";
import { dispatch_artifact_rename } from "./dispatch_artifact_rename";
import { dispatch_artifact_restore } from "./dispatch_artifact_restore";
import { dispatch_ask } from "./dispatch_ask";
import { dispatch_check } from "./dispatch_check";
import { dispatch_comment } from "./dispatch_comment";
import { dispatch_config } from "./dispatch_config";
import { dispatch_constraint } from "./dispatch_constraint";
import { dispatch_constraints } from "./dispatch_constraints";
import { dispatch_delete_comment } from "./dispatch_delete_comment";
import { dispatch_delete_message } from "./dispatch_delete_message";
import { dispatch_delivery_rank } from "./dispatch_delivery_rank";
import { dispatch_deploy } from "./dispatch_deploy";
import { dispatch_deploys } from "./dispatch_deploys";
import { dispatch_doc_edit } from "./dispatch_doc_edit";
import { dispatch_doc_read } from "./dispatch_doc_read";
import { dispatch_edit_ask } from "./dispatch_edit_ask";
import { dispatch_edit_comment } from "./dispatch_edit_comment";
import { dispatch_edit_message } from "./dispatch_edit_message";
import { dispatch_finding } from "./dispatch_finding";
import { dispatch_followers } from "./dispatch_followers";
import { dispatch_handoff_read } from "./dispatch_handoff_read";
import { dispatch_handoff_write } from "./dispatch_handoff_write";
import { dispatch_inbox } from "./dispatch_inbox";
import { dispatch_issues } from "./dispatch_issues";
import { dispatch_lens } from "./dispatch_lens";
import { dispatch_lenses } from "./dispatch_lenses";
import { dispatch_limits } from "./dispatch_limits";
import { dispatch_merge_bot_shadow } from "./dispatch_merge_bot_shadow";
import { dispatch_merge_bot_staging } from "./dispatch_merge_bot_staging";
import { dispatch_message } from "./dispatch_message";
import { dispatch_next_issue } from "./dispatch_next_issue";
import { dispatch_open_asks } from "./dispatch_open_asks";
import { dispatch_parent_approve } from "./dispatch_parent_approve";
import { dispatch_plan_approve } from "./dispatch_plan_approve";
import { dispatch_plans } from "./dispatch_plans";
import { dispatch_pointer } from "./dispatch_pointer";
import { dispatch_premortem_convert } from "./dispatch_premortem_convert";
import { dispatch_priorities } from "./dispatch_priorities";
import { dispatch_project } from "./dispatch_project";
import { dispatch_projects } from "./dispatch_projects";
import { dispatch_proposed } from "./dispatch_proposed";
import { dispatch_read } from "./dispatch_read";
import { dispatch_reject_suggestion } from "./dispatch_reject_suggestion";
import { dispatch_related } from "./dispatch_related";
import { dispatch_reopen_comment } from "./dispatch_reopen_comment";
import { dispatch_request_approval } from "./dispatch_request_approval";
import { dispatch_requirement } from "./dispatch_requirement";
import { dispatch_resolve_ask } from "./dispatch_resolve_ask";
import { dispatch_resolve_comment } from "./dispatch_resolve_comment";
import { dispatch_result } from "./dispatch_result";
import { dispatch_results } from "./dispatch_results";
import { dispatch_review } from "./dispatch_review";
import { dispatch_risk } from "./dispatch_risk";
import { dispatch_search } from "./dispatch_search";
import { dispatch_send_to_agent } from "./dispatch_send_to_agent";
import { dispatch_settle } from "./dispatch_settle";
import { dispatch_spec_form } from "./dispatch_spec_form";
import { dispatch_spec_source } from "./dispatch_spec_source";
import { dispatch_state } from "./dispatch_state";
import { dispatch_steps } from "./dispatch_steps";
import { dispatch_suggest } from "./dispatch_suggest";
import { dispatch_verification } from "./dispatch_verification";
import { dispatch_whoami } from "./dispatch_whoami";
import {
  BOARD_NEIGHBOUR_REFUSAL,
  BODY_BLOCK_RULE,
  CHECK_WRITE_RULES,
  componentsArgument,
  type DispatchToolSpec,
  FOLLOW_TARGET_RULE,
  followTargetArguments,
  followTargetValidation,
  ISSUE_REFERENCE,
  ISSUE_UPDATE_RULE,
  issueUpdateProblem,
  lazyToolSpecs,
  PLAN_TASK_WRITE_RULES,
  RELATED_CHECK_RESULT,
  SPEC_WRITING_POINTER,
} from "./shared";

export const dispatchToolSpecs = /* @__PURE__ */ lazyToolSpecs(
  () =>
    [
      ...issueFieldWrites({
        ISSUE_REFERENCE,
        BOARD_NEIGHBOUR_REFUSAL,
        CHECK_WRITE_RULES,
        PLAN_TASK_WRITE_RULES,
        RELATED_CHECK_RESULT,
        SPEC_WRITING_POINTER,
        PRIORITY_SCHEDULING,
        BODY_BLOCK_RULE,
        ISSUE_UPDATE_RULE,
        componentsArgument,
        issueUpdateProblem,
      }),
      dispatch_ask(),
      dispatch_edit_ask(),
      dispatch_resolve_ask(),
      dispatch_answer(),
      dispatch_resolve_comment(),
      dispatch_reopen_comment(),
      ...askFollowerWrites({ FOLLOW_TARGET_RULE, followTargetArguments, followTargetValidation }),
      dispatch_followers(),
      dispatch_comment(),
      dispatch_suggest(),
      dispatch_accept_suggestion(),
      dispatch_reject_suggestion(),
      dispatch_edit_comment(),
      dispatch_delete_comment(),
      dispatch_message(),
      dispatch_edit_message(),
      dispatch_delete_message(),
      dispatch_send_to_agent(),
      dispatch_doc_edit(),
      dispatch_doc_read(),
      dispatch_spec_form(),
      dispatch_request_approval(),
      dispatch_plan_approve(),
      dispatch_parent_approve(),
      dispatch_review(),
      dispatch_result(),
      dispatch_deploy(),
      dispatch_deploys(),
      dispatch_merge_bot_shadow(),
      dispatch_merge_bot_staging(),
      dispatch_verification(),
      dispatch_results(),
      dispatch_artifact(),
      dispatch_artifact_delete(),
      dispatch_artifact_restore(),
      dispatch_artifact_rename(),
      dispatch_read(),
      dispatch_search(),
      dispatch_related(),
      dispatch_config(),
      dispatch_next_issue(),
      dispatch_delivery_rank(),
      dispatch_issues(),
      dispatch_project(),
      dispatch_projects(),
      dispatch_priorities(),
      dispatch_architecture_sync(),
      dispatch_architecture_source(),
      dispatch_spec_source(),
      dispatch_open_asks(),
      dispatch_answers(),
      dispatch_whoami(),
      dispatch_limits(),
      dispatch_api(),
      dispatch_handoff_write(),
      dispatch_handoff_read(),
      dispatch_steps(),
      dispatch_plans(),
      dispatch_inbox(),
      dispatch_lens(),
      dispatch_finding(),
      dispatch_risk(),
      dispatch_requirement(),
      dispatch_check(),
      dispatch_constraint(),
      dispatch_constraints(),
      dispatch_pointer(),
      dispatch_lenses(),
      dispatch_state(),
      dispatch_settle(),
      dispatch_proposed(),
      dispatch_premortem_convert(),
    ] as const satisfies readonly DispatchToolSpec[]
);
