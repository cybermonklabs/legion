export type {
  Actor,
  ActorAct,
  ActorOrigin,
  Agent,
  AgentLiveView,
  AgentPodRow,
  AgentStateRow,
  Anchor,
  AnchorInput,
  AnswerAskInput,
  ApprovalGateLine,
  ApproverGrantResp,
  ApproverGrantsResponse,
  ArchitectureSource,
  Artifact,
  ArtifactApproval,
  ArtifactApprovalWithTrees,
  ArtifactBlock,
  ArtifactReview,
  ArtifactReviewEventPayload,
  ArtifactText,
  ArtifactUploadResponse,
  ArtifactVersionContent,
  ArtifactVersionText,
  ArtifactWithTrees,
  Ask,
  AskAnchorArtifact,
  AskAnswer,
  AskAnswerWithTrees,
  AskApproval,
  AskApprovalDocument,
  AskBlockArtifact,
  AskEdit,
  AskEditPrevious,
  AskEditPreviousWithTrees,
  AskEditWithTrees,
  AskFollower,
  AskLastReply,
  AskOption,
  AskOptionWithTrees,
  AskRead,
  AskResolution,
  AskResolutionWithTrees,
  AskThread,
  AskTurn,
  AskUrgency,
  AskWithTrees,
  AuthenticatedUser,
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockAttributeValue,
  BlockContentRule,
  BlockElementVersions,
  BlockPin,
  BlockSchema,
  BlockTypeSchema,
  BroadcastCreated,
  BroadcastExclusion,
  BroadcastRead,
  BroadcastRecipient,
  BroadcastSummary,
  ChangedReference,
  CheckBasis,
  CheckBlock,
  CheckResult,
  ChildStatusEventPayload,
  ClaimHolderLiveness,
  CollaboratorReason,
  Comment,
  CommentDelivery,
  CommentDeliveryEventPayload,
  CommentEventPayload,
  CommentMention,
  CommentRead,
  CommentWithTrees,
  CreateAgentMessageInput,
  CreateArtifactInput,
  CreateBroadcastInput,
  CreateCommentInput,
  CreatedProject,
  CreateIssueInput,
  CreateProjectInput,
  CredentialPendingResponse,
  CredentialPendingRow,
  CredentialSession,
  Decision,
  DecisionEntry,
  DecisionKeep,
  DecisionLink,
  DecisionResponse,
  DeliveryCapability,
  DeliveryDailyPoint,
  DeliveryDeployFlagCounts,
  DeliveryDeployJobTiming,
  DeliveryFailingJob,
  DeliveryFlagCounts,
  DeliveryJobTiming,
  DeliveryKpiStatus,
  DeliveryLeadTimeCell,
  DeliveryLeadTimeDay,
  DeliveryLeadTimeTiming,
  DeliveryLiveBody,
  DeliveryLiveCounts,
  DeliveryLiveDelta,
  DeliveryLiveFreshness,
  DeliveryLiveList,
  DeliveryLiveMap,
  DeliveryLiveResume,
  DeliveryLiveRevChanges,
  DeliveryLiveRevs,
  DeliveryLiveSnapshot,
  DeliveryLiveView,
  DeliveryPR,
  DeliveryRun,
  DeliveryRunJob,
  DeliveryRunProduction,
  DeliverySessionGroup,
  DeliverySpread,
  DeliveryTargets,
  DeliveryTimelineWithMeasures,
  DeliveryTiming,
  DeliveryTimingCell,
  DeliveryTimingDay,
  DeliveryUnownedIssue,
  DispatchEvent,
  DispatchScope,
  DispatchTokenScope,
  DisplayTree,
  DocumentRead,
  DocumentReferenceSummary,
  DocumentRole,
  DuplicateCandidate,
  EditCommentInput,
  EditOp,
  Event,
  EventsLiveResume,
  EventsLiveView,
  EventType,
  ExternalLink,
  GatedStep,
  GoingBlockData,
  GoingEndEvent,
  GoingEvent,
  GoingItemEvent,
  GraphEdge,
  GraphReferences,
  Handoff,
  HandoffBodies,
  HandoffBody,
  HandoffSummary,
  IDCandidate,
  InboxDismissRequest,
  InboxDismissResponse,
  InboxDismissSeen,
  InboxDocument,
  InboxListState,
  InboxReadRequest,
  InboxReadResponse,
  InboxRow,
  InboxThreadType,
  InboxTypedDismissRequest,
  InboxTypedReadRequest,
  Issue,
  IssueAskRow,
  IssueAskThreadRow,
  IssueCheckResults,
  IssueChild,
  IssueClaim,
  IssueClaimEventPayload,
  IssueCollaboratorAgent,
  IssueCollaboratorLegion,
  IssueCollaboratorPerson,
  IssueCollaborators,
  IssueComponents,
  IssueComponentsInput,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
  IssuePriority,
  IssueProgress,
  IssueRankInput,
  IssueReferenceSummary,
  IssueReferenceSummaryDocument,
  IssueReferences,
  IssueReferencesAnswer,
  IssueSteps,
  IssueSummary,
  IssueSummaryPage,
  ItemBlock,
  ItemBlocks,
  KnownSession,
  LauncherCredentialResp,
  LauncherCredentialsResponse,
  LegionIssueResponse,
  LegionIssueState,
  LegionIssueWaitingOn,
  LegionRoleClaim,
  LegionSetting,
  LiveAgentFrame,
  LiveClientFrame,
  LiveEnded,
  LiveError,
  LiveEventFrame,
  LiveEventsStart,
  LiveHeartbeat,
  LiveServerFrame,
  LiveSubscribe,
  LiveUnsubscribe,
  LiveView,
  MarkInboxReadPriority,
  Message,
  MessageDelivery,
  MessageDeliveryEventPayload,
  MessageDeliveryMode,
  MessageEventPayload,
  MessageRead,
  MessageWithTrees,
  MyAgreementChange,
  MyAgreementRow,
  MyAgreementsResponse,
  MyAnswerRow,
  MyAnswersResponse,
  MyAnswerToken,
  MyRepliesResponse,
  MyReplyAgentRow,
  MyReplyRow,
  MyReplyThreadRow,
  NewIssueSettings,
  OpenAskOwner,
  ParentStatusConflictIssue,
  PersonSignInResp,
  PersonSignInsResponse,
  ProgressCount,
  Project,
  RecordResponse,
  ReferenceLink,
  ReferenceQuestion,
  ReferenceQuestions,
  ReferenceTarget,
  ReferenceTargets,
  ReplyBlockWithTrees,
  RequirementCoverage,
  ResultCommitStands,
  SearchOperator,
  SearchResultKind,
  SessionAskCount,
  StateResponse,
  StatusChangeAnswer,
  StatusChangeEntry,
  StatusChangeInput,
  StepRecord,
  Subscriber,
  SubscriptionRemovedEventPayload,
  Suggestion,
  TargetCandidate,
  TextAsk,
  TextRewrite,
  TextWording,
  TmuxPlace,
  UpdateIssueInput,
  UserAgentState,
  UserAgentStateInput,
  UserAgentStates,
  UserIssueState,
  UserState,
  Version,
  WithWriteRecipients,
  WriteRecipient,
  WriteRecipientAttempt,
  WriteRecipients,
  WriteValue,
} from "@legion/contracts";
export type {
  AgentToken,
  ArchitectureComponentRead,
  ArchitectureTree,
  ArchitectureTreeComponent,
  ArchitectureTreeDependency,
  ArchitectureTreeIssue,
  ArchitectureTreeIssueRef,
  ArchitectureTreeNone,
  ArchitectureTreeNoneRead,
  ArchitectureTreeRetired,
  ArchitectureTreeSource,
  ArtifactV2,
  AskRewriteAnswer,
  CreatedAgentToken,
  CreatePriorityInput,
  DeliverySettings,
  DeliverySettingsInput,
  Member,
  PageOfArtifactV2,
  PageOfPersonNode,
  PatchPriorityInput,
  PersonNode,
  PrioritiesV2,
  Priority,
  PriorityAct,
  PriorityRow,
  PriorityWork,
  ProjectAccess,
  ProjectV2,
  SearchAsk,
  SearchOwner,
  SearchResult,
  SearchResultsV2,
  Suggestions,
  WriteSuggestion,
} from "@legion/contracts/dispatch-api-v2";

import type { IssueCollaboratorAgent, IssueCollaboratorLegion } from "@legion/contracts";
import type { SignedInUserV2 } from "@legion/contracts/dispatch-api-v2";

export type DispatchUser = Pick<SignedInUserV2, "login">;

export interface ProjectDefaultAssignee {
  readonly assignee: string;
  readonly project: string;
}

export type IssueCollaboratorLegionAgent = IssueCollaboratorAgent & {
  readonly legion: IssueCollaboratorLegion;
};

export type { DefineInput, Definition, DefinitionAgent } from "@legion/contracts/dispatch-api-v2";

export type TimelineRole = "plan" | "implement" | "test" | "review" | "accept" | "merge";

export interface TimelineRun {
  readonly role: TimelineRole;
  readonly attempt: number;
  readonly started_at: string | null;
  readonly ended_at: string | null;
  readonly result: string | null;
  readonly session_id: string;
  readonly agent: string;
}

export interface TimelinePullRequest {
  readonly kind: "pull_request";
  readonly repo: string;
  readonly number: number;
  readonly title: string;
  readonly url: string;
  readonly state: string;
  readonly draft: boolean;
  readonly opened_at: string | null;
  readonly awaits_first_review: boolean;
  readonly first_review_at: string | null;
  readonly merged_at: string | null;
  readonly closed_at: string | null;
}

export interface TimelineDocument {
  readonly kind: "document";
  readonly name: string;
  readonly ref: string;
  readonly at: string | null;
}

export type TimelineOutput = TimelinePullRequest | TimelineDocument;

export interface TimelineTask {
  readonly key: string;
  readonly label: string;
  readonly estimate_minutes: number | null;
  readonly needs: readonly string[];
  readonly in_plan: boolean;
  readonly done_at: string | null;
  readonly runs: readonly TimelineRun[];
  readonly outputs: readonly TimelineOutput[];
}

export interface IssueTimeline {
  readonly issue_key: string;
  readonly as_of: string;
  readonly due_date: string | null;
  readonly closed_at: string | null;
  readonly tasks: readonly TimelineTask[];
  readonly outputs: readonly TimelineOutput[];
}
