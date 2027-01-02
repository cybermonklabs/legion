import { DispatchClient } from "../dispatch-http";

export type ClientMethod = Exclude<
  {
    [K in keyof DispatchClient]: DispatchClient[K] extends (...args: never[]) => unknown
      ? K
      : never;
  }[keyof DispatchClient],
  "fetchImpl"
>;

const actor = { kind: "session" as const, id: "session-1" };
const file = { name: "notes.md", file: new Blob(["# Notes"], { type: "text/markdown" }), actor };
const inline = { name: "notes.md", content: "# Notes", actor };
const carry = {
  actor,
  check: "k1",
  commit: "1".repeat(40),
  carried_from: "2".repeat(40),
  reason: "Only an unrelated guide changed.",
};

const AT = { asOf: "2026-11-10T12:00:00Z" };

export const CALLS: Record<ClientMethod, (client: DispatchClient) => Promise<unknown>> = {
  issue: (client) => client.issue({ project: "DSP", title: "A title", actor }),
  applyConversationNodes: (client) =>
    client.applyConversationNodes("DSP-1", {
      actor,
      ops: [
        {
          op: "create",
          kind: "requirement",
          under: "dispatch://DSP-1/ask/01234567-0000-4000-8000-000000000001",
          text: "A reload keeps every saved row.",
        },
      ],
    }),
  checkInReportForm: (client) => client.checkInReportForm("DSP-1"),
  sendCheckInReport: (client) =>
    client.sendCheckInReport("DSP-1", {
      actor,
      check_in_id: "0193f0aa-0000-7000-8000-000000000002",
      fields: {
        overall: "On time: the report reaches the thread today.",
        finished: [],
        doing: ["The command's tests."],
        blocked: [],
        from_you: [],
        tasks: [],
      },
    }),
  issueTreeViewPage: (client) => client.issueTreeViewPage("DSP-1", "plan", "next-page"),
  resolveIssue: (client) => client.resolveIssue("owner/repo#1", AT),
  outsideDeadline: (client) => client.outsideDeadline(() => client.whoami()),
  listIssuePage: (client) => client.listIssuePage({}, { limit: 1, offset: 0 }, AT),
  listAllIssues: (client) => client.listAllIssues({}, AT),
  projectIssues: (client) => client.projectIssues("DSP", "todo"),
  listProjectArtifacts: (client) => client.listProjectArtifacts("DSP", false, AT),
  listProjectDocuments: (client) => client.listProjectDocuments("DSP", { reference: "notes.md" }),
  listIssueArtifacts: (client) => client.listIssueArtifacts("DSP-1", AT),
  markdownRoundTrip: (client) => client.markdownRoundTrip("# Notes\n", false),
  fileRoundTrip: (client) => client.fileRoundTrip(new TextEncoder().encode("# Notes\n"), false),
  recordSpecCheckResult: (client) =>
    client.recordSpecCheckResult("DSP", {
      commit: "1".repeat(40),
      check: "Typecheck",
      verdict: "pass",
    }),
  specCheckResults: (client) => client.specCheckResults("DSP", "1".repeat(40)),
  projectArtifact: (client) => client.projectArtifact("DSP", inline),
  getProjectArtifact: (client) => client.getProjectArtifact("DSP", "notes", AT),
  agentArtifact: (client) => client.agentArtifact("session-1", file),
  getAgentArtifact: (client) => client.getAgentArtifact("session-1", "notes", AT),
  getIssueArtifact: (client) => client.getIssueArtifact("DSP-1", "notes", AT),
  search: (client) => client.search("notes", {}, AT),
  related: (client) => client.related("DSP", { title: "A title", text: "Some text." }),
  deliveryRankAcross: (client) => client.deliveryRankAcross({ issues: ["DSP-1"] }),
  deliveryRank: (client) => client.deliveryRank("DSP", { returned: [], starting: ["DSP-1"] }),
  getIssue: (client) => client.getIssue("DSP-1", [], AT),
  updateIssue: (client) => client.updateIssue("DSP-1", { status: "testing", actor }),
  closeIssue: (client) =>
    client.closeIssue("DSP-1", {
      request_id: "01234567-0000-4000-8000-000000000002",
      expected_revision: 3,
      reason: "The work was superseded.",
    }),
  changeIssueStatus: (client) =>
    client.changeIssueStatus("DSP-1", { status: "in_progress", unlink_children: true, actor }),
  dryRunStatusChange: (client) =>
    client.dryRunStatusChange("DSP-1", { status: "done", include_children: true, actor }),
  claimIssue: (client) => client.claimIssue("DSP-1", { actor }),
  releaseIssueClaim: (client) => client.releaseIssueClaim("DSP-1", { actor }),
  listMilestones: (client) => client.listMilestones("DSP-1"),
  putMilestone: (client) =>
    client.putMilestone("DSP-1", "first-eval", { actor, name: "First evaluation" }),
  removeMilestone: (client) => client.removeMilestone("DSP-1", "first-eval", { actor }),
  getIssueEvents: (client) => client.getIssueEvents("DSP-1", 0, 200, AT),
  read: (client) => client.read("DSP-1", [], {}, AT),
  ask: (client) => client.ask("DSP-1", { question: "Which?", actor } as never),
  compareAsk: (client) => {
    const { signal } = new AbortController();
    const ask = { question: "Which?", actor } as never;
    return Promise.allSettled([
      client.compareAsk({ kind: "issue", issue: "DSP-1" }, ask, signal),
      client.compareAsk({ kind: "document", id: "artifact-1" }, ask, signal),
    ]);
  },
  openAsks: (client) => client.openAsks("session-1", undefined, AT),
  openAsksForProject: (client) => client.openAsksForProject("DSP", AT),
  priorities: (client) => client.priorities(["DSP"]),
  sessionAnswers: (client) => client.sessionAnswers("session-1", {}, AT),
  unsubscribeRequests: (client) => client.unsubscribeRequests("session-1", { limit: 1, offset: 0 }),
  reportUnsubscribeRequest: (client) => client.reportUnsubscribeRequest("session-1", "dispatch-1"),
  reportHeldMessages: (client) => client.reportHeldMessages("session-1", 1, "record_unsaved"),
  agentStates: (client) => client.agentStates(["session-1"]),
  whoami: (client) => client.whoami(),
  limits: (client) => client.limits(),
  readRoute: (client) => client.readRoute("/api/v1/issues/DSP-1/events?limit=200"),
  sendRoute: (client) => client.sendRoute("POST", "/api/v1/issues/DSP-1/comments", "{}"),
  myInbox: (client) => client.myInbox(AT),
  credentialPending: (client) => client.credentialPending(),
  createProject: (client) => client.createProject({ key: "DSP", name: "Dispatch" } as never),
  listProjects: (client) => client.listProjects(),
  listArchitectureSources: (client) => client.listArchitectureSources("DSP"),
  syncArchitectureSources: (client) => client.syncArchitectureSources("DSP"),
  listSpecSources: (client) => client.listSpecSources("DSP"),
  resolveAsk: (client) => client.resolveAsk("ask-1", { state: "resolved", reason: "Done.", actor }),
  answerAsk: (client) =>
    client.answerAsk("ask-1", { selected: ["Ship"], expected_edited_at: null, actor }),
  requestApproval: (client) => client.requestApproval("artifact-1", { actor, summary: "Spec" }),
  planApprove: (client) => client.planApprove("artifact-1", { actor, version: 2 }),
  reviewArtifact: (client) => client.reviewArtifact("artifact-1", 2, { state: "approved" }),
  recordResult: (client) =>
    client.recordResult("DSP-1", {
      actor,
      check: "k1",
      verdict: "pass",
      commit: "1111111111111111111111111111111111111111",
    }),
  dryRunResult: (client) =>
    client.dryRunResult("DSP-1", {
      actor,
      check: "k1",
      verdict: "pass",
      commit: "1111111111111111111111111111111111111111",
    }),
  carryResult: (client) => client.carryResult("DSP-1", carry),
  dryRunCarryResult: (client) => client.dryRunCarryResult("DSP-1", carry),
  mergedWorkflowPull: (client) =>
    client.mergedWorkflowPull("DSP-1", {
      claim: "legion-dsp-1-implementer",
      launch: 1,
      repository: "acme/widgets",
      branch: "legion/DSP-1",
      head: "1".repeat(40),
    }),
  writePersonWait: (client) => {
    const id = "00000000-0000-4000-8000-000000000001";
    return Promise.allSettled([
      client.writePersonWait("DSP-1", id, {
        ask_id: "00000000-0000-4000-8000-000000000002",
        ask_revision: 8,
        deadline: AT.asOf,
      }),
      client.writePersonWait("DSP-1", id, { answer_event_id: 12, disposition: "received" }),
    ]);
  },
  reportWorkflowRun: (client) =>
    client.reportWorkflowRun(
      "DSP-1",
      "00000000-0000-4000-8000-000000000001",
      {
        launch: 1,
        binding_id: "00000000-0000-4000-8000-000000000002",
        summary: "Tests pass.",
        verdict: "pass",
        body: "{}",
      },
      undefined,
      "bound-report-attempt"
    ),
  readWorkflowRunReportReceipt: (client) =>
    client.readWorkflowRunReportReceipt("DSP-1", "00000000-0000-4000-8000-000000000001", {
      launch: 1,
      binding_id: "00000000-0000-4000-8000-000000000002",
      receiptId: "00000000-0000-4000-8000-000000000003",
    }),
  issueResults: (client) => client.issueResults("DSP-1", undefined, AT),
  retractResult: (client) =>
    client.retractResult("result-1", { reason: "The run read a stale build.", actor }),
  recordDeploy: (client) =>
    client.recordDeploy({ repo: "acme/widgets", program: "worker", commit: "1".repeat(40) }),
  deploys: (client) => client.deploys("acme/widgets"),
  mergeBotShadow: (client) => client.mergeBotShadow("acme/widgets", "2026-12-07"),
  mergeBotStaging: (client) => client.mergeBotStaging("acme/widgets", "2026-12-07"),
  issueCoverage: (client) => client.issueCoverage("DSP-1"),
  issueCheckIn: (client) => client.issueCheckIn("DSP-1"),
  sessionCheckIns: (client) => client.sessionCheckIns("session-1"),
  recordCheckInReminder: (client) =>
    client.recordCheckInReminder("session-1", "DSP-1", "check-in-1"),
  editAsk: (client) => client.editAsk("ask-1", { question: "Which one?", actor } as never),
  comment: (client) => client.comment("DSP-1", { body: "Shipped.", actor }),
  listIssueAsks: (client) => client.listIssueAsks("DSP-1", undefined, AT),
  getArtifactAsks: (client) => client.getArtifactAsks("artifact-1", undefined, AT),
  artifactAsk: (client) => client.artifactAsk("artifact-1", { question: "Which?", actor } as never),
  suggest: (client) => client.suggest("DSP-1", { replace_with: "better", actor } as never),
  getArtifactComments: (client) => client.getArtifactComments("artifact-1", AT),
  artifactComment: (client) => client.artifactComment("artifact-1", { body: "Noted.", actor }),
  artifactSuggest: (client) =>
    client.artifactSuggest("artifact-1", { replace_with: "better", actor } as never),
  message: (client) => client.message("DSP-1", { body: "Shipped.", actor }),
  agentMessage: (client) =>
    client.agentMessage("session-1", { body: "DSP-1: please take this.", delivery: "aside" }),
  agentComment: (client) =>
    client.agentComment("session-1", { body: "DSP-1: please take this.", delivery: "aside" }),
  directReply: (client) =>
    client.directReply("comment-1", { body: "Done.", attempt: 1, actor }, { followUp: true }),
  messageReply: (client) => client.messageReply("message-1", { body: "Done.", actor } as never),
  deliveryReply: (client) => client.deliveryReply("message", "message-1", { body: "Done." }),
  getMessage: (client) => client.getMessage("DSP-1", "message-1", AT),
  getMessageThread: (client) => client.getMessageThread("message-1", "session-1", AT),
  editMessage: (client) => client.editMessage("message-1", { body: "Corrected.", actor }),
  deleteMessage: (client) => client.deleteMessage("message-1", actor),
  messageHistory: (client) => client.messageHistory("message-1", "session-1", AT),
  issueLegion: (client) => client.issueLegion("DSP-1"),
  issueMessages: (client) => client.issueMessages("DSP-1", AT),
  acceptMessageDelivery: (client) => client.acceptMessageDelivery("message-1", 1, { actor }),
  acceptCommentDelivery: (client) => client.acceptCommentDelivery("comment-1", 1, { actor }),
  artifact: (client) => client.artifact("DSP-1", file),
  getArtifact: (client) => client.getArtifact("artifact-1", AT),
  deleteArtifact: (client) => client.deleteArtifact("artifact-1", actor),
  restoreArtifact: (client) => client.restoreArtifact("artifact-1", actor),
  docRead: (client) => client.docRead("artifact-1", undefined, AT),
  docReadWithBlocks: (client) => client.docReadWithBlocks("artifact-1", AT),
  specForm: (client) => client.specForm("artifact-1", 2),
  fileVersion: (client) => client.fileVersion("artifact-1", 1, AT),
  artifactBlocks: (client) => client.artifactBlocks("artifact-1"),
  issueArtifactBlocks: (client) => client.issueArtifactBlocks("DSP-1", "spec", AT),
  projectArtifactBlocks: (client) => client.projectArtifactBlocks("DSP", "notes-md", AT),
  docEdit: (client) =>
    client.docEdit("artifact-1", { ops: [{ op: "delete", find: "old" }], actor } as never),
  renameArtifact: (client) => client.renameArtifact("artifact-1", { name: "Notes.md", actor }),
  getArtifactEvents: (client) => client.getArtifactEvents("artifact-1", 0, 200, AT),
  getArtifactReviews: (client) => client.getArtifactReviews("artifact-1"),
  getAsk: (client) => client.getAsk("ask-1", AT),
  followAsk: (client) => client.followAsk("ask-1", "session-1", actor),
  unfollowAsk: (client) => client.unfollowAsk("ask-1", "session-1", actor),
  followCommentThread: (client) => client.followCommentThread("comment-1", "session-1", actor),
  unfollowCommentThread: (client) => client.unfollowCommentThread("comment-1", "session-1", actor),
  listCommentThreadFollowers: (client) => client.listCommentThreadFollowers("comment-1"),
  getComment: (client) => client.getComment("comment-1", AT),
  resolveComment: (client) => client.resolveComment("comment-1", actor),
  reopenComment: (client) => client.reopenComment("comment-1", actor),
  acceptSuggestion: (client) => client.acceptSuggestion("comment-1", actor),
  rejectSuggestion: (client) => client.rejectSuggestion("comment-1", actor),
  editComment: (client) => client.editComment("comment-1", { body: "Corrected.", actor }),
  deleteComment: (client) => client.deleteComment("comment-1", actor),
  commentHistory: (client) => client.commentHistory("comment-1", AT),
  getComments: (client) => client.getComments("DSP-1", AT),
  getIssueReferenceSummary: (client) => client.getIssueReferenceSummary("DSP-1"),
  getIssueMentions: (client) =>
    client.getIssueMentions("DSP-1", { relation: "mentions_in", limit: 200, offset: 0 }),
  getReferences: (client) => client.getReferences({ to: "DSP-1" }),
  readLinksWithin: (client) => client.readLinksWithin("dispatch://DSP-1"),
  writeHandoff: (client) => client.writeHandoff("DSP-1", "implement", { body: "{}", actor }),
  listHandoffs: (client) => client.listHandoffs("DSP-1"),
  latestHandoff: (client) => client.latestHandoff("DSP-1", "implement"),
  handoff: (client) => client.handoff("handoff-1"),
  listSteps: (client) => client.listSteps("DSP-1"),
  changeClaimStep: (client) =>
    client.changeClaimStep("DSP-1", "prepare", { actor, action: "start" }),
  saveClaimPlan: (client) =>
    client.saveClaimPlan("DSP-1", {
      id: "3f0c8a52-6d1e-5b7a-9c2d-4e8f1a6b7c90",
      actor,
      previous_version: 0,
      version: 1,
      tasks: [{ id: "prepare", needs: [], steps: [] }],
    }),
  listIssueSubscribers: (client) => client.listIssueSubscribers("DSP-1"),
  listFinishedIssues: (client) =>
    client.listFinishedIssues("DSP", {
      from: "2026-11-01T00:00:00Z",
      to: "2026-11-17T00:00:00Z",
    }),
  listFinishedIssuePage: (client) => client.listFinishedIssuePage("DSP", { limit: 20 }),
};

export function clientMethodNames(): string[] {
  return Object.getOwnPropertyNames(DispatchClient.prototype).filter((name) => {
    const property = Object.getOwnPropertyDescriptor(DispatchClient.prototype, name);
    return name !== "constructor" && typeof property?.value === "function";
  });
}
