// The shapes no route answers - the live socket's frames, the event payloads the bus carries, the
// closed enums whose values are read too, and the helpers named in `hand-written-shapes.md` -
// stay `@legion/contracts`' own.
export type {
  AgentLiveView,
  ArtifactReviewEventPayload,
  ArtifactVersionContent,
  Ask,
  AskEdit,
  AskTurn,
  AskUrgency,
  AuthenticatedUser,
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockContentRule,
  BlockElementVersions,
  BlockSchema,
  BlockTypeSchema,
  ChangedReference,
  ChildStatusEventPayload,
  ClaimHolderLiveness,
  CollaboratorReason,
  CommentDeliveryEventPayload,
  CommentEventPayload,
  CreateArtifactInput,
  CreatedProject,
  DeliveryCapability,
  DeliveryColorFacet,
  DeliveryFacet,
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
  DeliveryLiveWindow,
  DispatchEvent,
  DispatchScope,
  DispatchTokenScope,
  DisplayTree,
  DocumentRole,
  EventsLiveResume,
  EventsLiveView,
  EventType,
  GatedStep,
  GraphEdge,
  IDCandidate,
  InboxListState,
  IssueClaimEventPayload,
  IssuePriority,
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
  MessageDeliveryEventPayload,
  MessageDeliveryMode,
  MessageEventPayload,
  MyReplyAgentRow,
  MyReplyThreadRow,
  SearchOperator,
  SearchResultKind,
  SearchResultsPage,
  SubscriptionRemovedEventPayload,
} from "@legion/contracts";
export type {
  Actor,
  ActorAct,
  ActorOrigin,
  Agent,
  AgentMarkV2Input,
  AgentToken,
  Anchor,
  AnchorInput,
  AnswerAskStateInput,
  ApproverGrantResp,
  ArchitectureComponentRead,
  ArchitectureSource,
  ArchitectureTree,
  ArchitectureTreeComponent,
  ArchitectureTreeIssue,
  ArchitectureTreeIssueRef,
  ArchitectureTreeNone,
  ArchitectureTreeNoneRead,
  ArchitectureTreeRetired,
  ArchitectureTreeSource,
  ArtifactApprovalWithTrees,
  ArtifactBlock,
  ArtifactReview,
  ArtifactReviewRead,
  ArtifactVersionText,
  AskAnchorArtifact,
  AskAnswer,
  AskAnswerWithTrees,
  AskApproval,
  AskApprovalDocument,
  AskBlockArtifact,
  AskEditPrevious,
  AskEditPreviousWithTrees,
  AskEditWithTrees,
  AskFollower,
  AskLastReply,
  AskMarkV2,
  AskOption,
  AskOptionWithTrees,
  AskResolution,
  AskResolutionWithTrees,
  BlockAttributeValue,
  BlockPath,
  BlockPin,
  BroadcastCreated,
  BroadcastExclusion,
  BroadcastRead,
  BroadcastRecipient,
  BroadcastSummary,
  CheckBasis,
  CheckResult,
  CollaboratorV2,
  Comment,
  CommentDelivery,
  CommentMention,
  CommentWithTrees,
  CreateAgentMessageInput,
  CreateBroadcastV2Input,
  CreateCommentInput,
  CreatedAgentToken,
  CreateIssueInput,
  CreatePriorityInput,
  CreateProjectInput,
  CredentialCapabilities,
  CredentialPendingRow,
  CredentialSession,
  DashboardBuildV2,
  Decision,
  DecisionEntry,
  DecisionKeep,
  DecisionLink,
  DeclineAskStateInput,
  DeliveryComponent,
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
  DeliveryMeasuresResponse,
  DeliveryPipelineResponse,
  DeliveryPR,
  DeliveryRun,
  DeliveryRunDetail,
  DeliveryRunJob,
  DeliveryRunJobDetail,
  DeliveryRunProduction,
  DeliverySessionGroup,
  DeliverySettings,
  DeliverySettingsInput,
  DeliverySpread,
  DeliveryTargets,
  DeliveryTimelineWithMeasures,
  DeliveryTiming,
  DeliveryTimingCell,
  DeliveryTimingDay,
  DeliveryUnownedIssue,
  DeliveryWaitingPR,
  DispatchUser,
  DuplicateCandidate,
  EditCommentInput,
  EditOp,
  Event,
  ExternalLink,
  GraphEdgeWithTrees,
  GraphNodeRead,
  Handoff,
  HandoffBodies,
  HandoffBody,
  HandoffSummary,
  HandoffV2,
  InboxDocument,
  InboxIssue,
  InboxThreadFilters,
  Issue,
  IssueChild,
  IssueClaim,
  IssueCollaboratorLegion,
  IssueCollaboratorsV2,
  IssueComponents,
  IssueComponentsInput,
  IssueCoverage,
  IssueDesignGate,
  IssueMarkV2Input,
  IssueProgress,
  IssueRankInput,
  ItemBlock,
  ItemBlocks,
  KnownSession,
  LauncherCredentialResp,
  LegionIssueResponse,
  LegionIssueState,
  LegionIssueWaitingOn,
  LegionRoleClaim,
  LegionSetting,
  MarkItemV2,
  MarkSetV2,
  MarksPatchV2Input,
  MarkUpdatesV2,
  MarkV2,
  MessageDelivery,
  MessageWithTrees,
  MyAnswerRow,
  MyReplyRow,
  MyThreadsV2,
  NewIssueSettings,
  OpenAskOwner,
  PageOfMyAnswerRow,
  ParentStatusConflictIssue,
  PatchIssueV2Input,
  PatchPriorityInput,
  PersonNode,
  PersonSignInResp,
  PrioritiesV2,
  Priority,
  PriorityAct,
  PriorityIssue,
  PriorityRow,
  PriorityWork,
  PriorityWorkParkedV2,
  ProgressCount,
  ProjectV2,
  RecordResponse,
  ReferencesV2,
  ReferenceTarget,
  ReplyBlockWithTrees,
  RequirementCoverage,
  ResultCommitStands,
  SearchArtifactRef,
  SearchAsk,
  SearchOwner,
  StatusChangeAnswer,
  StatusChangeEntry,
  StepRecord,
  Subscriber,
  Suggestion,
  Suggestions,
  TargetCandidate,
  TextAsk,
  TmuxPlace,
  Version,
  WorkUnderNoPriorityV2,
  WriteSuggestion,
} from "@legion/contracts/dispatch-api-v2";

import type { DispatchEvent } from "@legion/contracts";
import type {
  AgentMessageV2 as AgentMessageV2Document,
  ArtifactUploadV2 as ArtifactUploadV2Document,
  ArtifactV2 as ArtifactV2Document,
  AskListV2 as AskListV2Document,
  AskMarkV2,
  AskThreadV2 as AskThreadDocument,
  AskThreadItemV2 as AskThreadItemV2Document,
  AskV2 as AskV2Document,
  AskWriteV2 as AskWriteV2Document,
  CheckV2 as CheckV2Document,
  CollaboratorV2,
  CommentReadV2 as CommentReadV2Document,
  CommentThreadV2 as CommentThreadV2Document,
  IssueChecksV2 as IssueChecksV2Document,
  IssueCollaboratorLegion,
  IssueDecisionsV2 as IssueDecisionsV2Document,
  IssueReachV2 as IssueReachV2Document,
  IssueReadV2 as IssueReadV2Document,
  IssueSummaryV2 as IssueSummaryDocument,
  LogPageOfEvent as LogPageOfEventDocument,
  MarkV2,
  MessageReadV2 as MessageReadV2Document,
  MessageThreadItemV2 as MessageThreadItemV2Document,
  MessageThreadV2 as MessageThreadV2Document,
  PageOfAskThreadItemV2 as PageOfAskThreadItemV2Document,
  PageOfCommentThreadV2 as PageOfCommentThreadV2Document,
  PageOfMessageThreadItemV2 as PageOfMessageThreadItemV2Document,
  PageOfPersonNode as PageOfPersonNodeDocument,
  ReferenceRowV2 as ReferenceRowV2Document,
  SearchResultV2 as SearchResultDocument,
  SearchResultsV2 as SearchResultsV2Document,
} from "@legion/contracts/dispatch-api-v2";

import type { Live, Query } from "./paths";

/** The shapes below are the document's, as a read that names no `as_of` answers them (`Live`):
 *  the members that only a read at a past time leaves out are present. Each keeps the name the
 *  app reads it by. */
export type AgentMessageV2 = Live<AgentMessageV2Document>;
export type ArtifactUploadV2 = Live<ArtifactUploadV2Document>;
export type ArtifactV2 = Live<ArtifactV2Document>;

/** One document as a list of documents holds it (`api.listArtifacts`, `api.listProjectArtifacts`):
 *  those reads ask for no blocks, so a row names none, and the members of a block that a read at a
 *  past time leaves out (`INSTANT_READS`, `whole-list-census.ts`) are none of a row's. */
export type ListedArtifact = Omit<ArtifactV2, "blocks">;
export type AskListV2 = Live<AskListV2Document>;
export type AskThreadItemV2 = Live<AskThreadItemV2Document>;
export type AskThread = Live<AskThreadDocument>;
export type AskV2 = Live<AskV2Document>;
export type AskWriteV2 = Live<AskWriteV2Document>;
export type CheckV2 = Live<CheckV2Document>;
export type CommentReadV2 = Live<CommentReadV2Document>;
export type CommentThreadV2 = Live<CommentThreadV2Document>;
export type IssueChecksV2 = Live<IssueChecksV2Document>;
export type IssueDecisionsV2 = Live<IssueDecisionsV2Document>;
export type IssueReachV2 = Live<IssueReachV2Document>;
export type IssueReadV2 = Live<IssueReadV2Document>;
export type IssueSummary = Live<IssueSummaryDocument>;
export type MessageReadV2 = Live<MessageReadV2Document>;
export type MessageThreadItemV2 = Live<MessageThreadItemV2Document>;
export type MessageThreadV2 = Live<MessageThreadV2Document>;
export type PageOfPersonNode = Live<PageOfPersonNodeDocument>;
export type ReferenceRowV2 = Live<ReferenceRowV2Document>;
export type SearchResult = Live<SearchResultDocument>;
export type SearchResultsV2 = Live<SearchResultsV2Document>;

/** What the issue page's read of an issue includes (`include=`) beyond the issue's own fields: its
 *  open asks, its children, its progress, its design gates, where its route reaches (`reach`) and
 *  how many items cite it. The route answers each only as `include` asks for it. The page's read
 *  (`api.getIssue`) and the browser-test driver's (`getIssue`, `e2e/api.ts`) send exactly these. */
export const ISSUE_DETAILS = [
  "open_asks",
  "children",
  "progress",
  "design_gates",
  "reach",
  "referenced_by_count",
] as const satisfies readonly NonNullable<
  Query<"/api/v2/issues/{key}", "get">["include"]
>[number][];

/** One issue as the issue page reads it (`api.getIssue`): the issue's own read with every member
 *  `ISSUE_DETAILS` includes. The route answers each only as it is asked for, so the document marks
 *  each optional; this names the read that asked for all of them. */
export type IssueDetails = IssueReadV2 &
  Required<Pick<IssueReadV2, (typeof ISSUE_DETAILS)[number]>>;

/** One ask read with its thread (`include=thread`): its replies, rewordings, answers, followers,
 *  claimant and route. The route answers the thread only as it is asked for, so the document
 *  marks it optional; this names the read that asked for it. */
export type AskWithThread = AskV2 & { readonly thread: AskThread };

/** One ask as the Inbox lists it (`api.getInbox`): with its thread and the viewer's own mark on
 *  it, which holds their snooze (`include=thread,mark`). */
export type InboxRow = AskWithThread & { readonly mark: AskMarkV2 };

/** One ask thread of the Threads page's ask log, with the thread it carries under
 *  `include=thread`: the route answers the thread only as it is asked for, so the document marks
 *  it optional; this names the read that asked for it. */
export type AskThreadWithThread = AskThreadItemV2 & { readonly thread: AskThread };

/** One page of the issue's comment threads, newest last activity first
 *  (`GET /api/v2/issues/{key}/comment-threads`): each item the thread's first comment with its
 *  replies, and its `last_activity_at`. */
export type CommentThreadPage = Live<PageOfCommentThreadV2Document>;

/** One page of the issue's message threads (`GET /api/v2/issues/{key}/message-threads`). */
export type MessageThreadPage = Live<PageOfMessageThreadItemV2Document>;

/** One page of the issue's ask threads with each ask's thread
 *  (`GET /api/v2/issues/{key}/ask-threads?include=thread`). */
export type AskThreadPage = Omit<Live<PageOfAskThreadItemV2Document>, "items"> & {
  readonly items: AskThreadWithThread[] | null;
};

/** One page of an issue's event log (`GET /api/v2/issues/{key}/events`), newest first under
 *  `sort=-seq`. The document types every event's `payload` as `unknown`, because Go carries it as
 *  the bytes it was written as and no OpenAPI schema can say which payload belongs to which
 *  `type`; `DispatchEvent` is that union over the same bytes, so this page's items are named
 *  here rather than read. */
export type EventsPage = Omit<Live<LogPageOfEventDocument>, "items"> & {
  readonly items: DispatchEvent[] | null;
};

/** One document read with its text (`include=text`): its markdown, the token a write of it goes
 *  under and whether that markdown is a version's. `version` is the version it stands on, absent
 *  for a document with none. */
export type ArtifactText = ArtifactV2 & {
  readonly markdown: string;
  readonly token: string;
  readonly unsettled: boolean;
};

/** The person's marks of one kind by the id each names - an issue's key, a session's id - as the
 *  page reads one object's state by its id. `GET /api/v2/me/marks` lists them; this is that list
 *  keyed, which is how `["user-state"]` and `["user-agent-state"]` hold them. */
export type Marks = Readonly<Record<string, MarkV2>>;

/** An issue's references as the Artifacts tab holds them (`["issue", key, "references"]`): the
 *  rows of `GET /api/v2/issues/{key}/references` under `relation=links`, each node the issue's
 *  own content links to, and under `relation=linked_from`, each node that links to the issue or
 *  to its own content, every page of each. */
export interface IssueReferencesRead {
  readonly links: ReferenceRowV2[];
  readonly linked_from: ReferenceRowV2[];
}

/** A collaborator session the Legion registry knows: its `legion` entry is never absent. Both
 *  readers that keep such sessions apart from the rest - the Collaborators tab's Legion sections
 *  and the composer's "Not running" options - narrow to this with a type guard of their own, so
 *  the narrowed shape is named once here. */
export type IssueCollaboratorLegionAgent = CollaboratorV2 & {
  readonly kind: "session";
  readonly session_id: string;
  readonly legion: IssueCollaboratorLegion;
};
