/**
 * The stored texts of the v1 contract, each as the schema that declares it and the text's own
 * field (`schema.field`): a property beside which the schema declares the text's display tree,
 * `<field>_tree`, or `<field>_trees` for a list of texts. The pair names the text, and the field
 * alone does not: `PersonNode.title` is a stored text, and the `title` of an issue or an agent,
 * beside which no schema declares a tree, is none.
 *
 * Two tests read this one list, and each holds it to the contract as it reads the contract: the
 * recordings' test (`e2e/__tests__/stub-recordings.test.ts`) to the pairs the OpenAPI document
 * declares, and the dashboard's (`features/refs/surface-lists.test.ts`) to the pairs the
 * generated contract declares. A commit that adds a tree adds its pair here, and one that takes
 * a tree away takes its pair out.
 */
export const TREE_PAIRS: readonly string[] = [
  "AcceptSuggestionResponse.body",
  "AgentComment.body",
  "AgentCommentRow.body",
  "AgentConversationMessage.body",
  "ArchitectureComponentRead.prose",
  "ArchitectureTreeNoneRead.reason",
  "ArtifactApprovalWithTrees.reason",
  "ArtifactReviewRead.reason",
  "ArtifactText.markdown",
  "ArtifactVersionText.markdown",
  "AskAnswerWithTrees.selected",
  "AskAnswerWithTrees.text",
  "AskEditPreviousWithTrees.question",
  "AskMentionResponse.question",
  "AskOptionWithTrees.description",
  "AskOptionWithTrees.label",
  "AskResolutionWithTrees.reason",
  "AskThreadRow.question",
  "AskWithTrees.question",
  "BlockPinRead.text",
  "BroadcastCreated.body",
  "BroadcastRead.body",
  "BroadcastSummary.body",
  "CheckBlock.text",
  "CheckResult.observed",
  "CommentWithTrees.body",
  "CommentWriteResponse.body",
  "ConstraintRead.measurement",
  "ConstraintRead.reference",
  "ConstraintRead.standard",
  "ConstraintRead.taken_where",
  "ConstraintRead.value",
  "Decision.text",
  "DecisionEntry.answer",
  "DecisionEntry.text",
  "GoingRequest.words",
  "GraphExcerpt.text",
  "GraphExcerptWithTrees.text",
  "GraphNodeRead.text",
  "InboxRow.question",
  "IssueAskRow.question",
  "IssueMessageResponse.body",
  "IssueOpenAsk.question",
  "ItemBlock.text",
  "LensFinding.text",
  "LensFindingRead.text",
  "LensInvoked.verdict",
  "LensKindRead.words",
  "LensKindSourceRead.reference",
  "LensKindSourceRead.standard",
  "LensRead.verdict",
  "LensReadKind.words",
  "MessageReplyResult.body",
  "MessageWithTrees.body",
  "MyAnswerReply.body",
  "MyAnswerRow.question",
  "MyReplyReply.first_line",
  "MyReplyRow.subject",
  "MyReviewRow.reason",
  "OpenAsk.question",
  "PersonNode.title",
  "PostHistoryEntry.body",
  "PremortemLens.verdict",
  "PremortemRisk.early_warning",
  "PremortemRisk.heading",
  "PremortemRisk.prevention",
  "Priority.description",
  "PriorityAct.value",
  "PriorityRow.description",
  "ReferenceLink.name",
  "ReferenceTarget.name",
  "ReferencedBy.excerpt",
  "ReplyBlockWithTrees.text",
  "RequirementCoverage.text",
  "RiskRead.early_warning",
  "RiskRead.heading",
  "RiskRead.prevention",
  "RiskWritten.early_warning",
  "RiskWritten.heading",
  "RiskWritten.prevention",
  "SearchResult.snippet",
  "SessionAnswer.selected",
  "SessionAnswer.text",
  "SessionAnswerAsk.question",
  "TextAsk.answer",
  "TextAsk.selected",
  "TextWordingWithTrees.body",
  "WriteSuggestion.snippet",
];

/** The pairs whose tree their schema carries for some kinds of member alone, each with those
 *  kinds, by the member's own `kind`. A reference target's name has a tree only where the member
 *  names a node of the node-model kinds by the node's own id - an interaction, a lens, a risk, a
 *  constraint, a lens kind - and never where it names an issue, a block, an ask or any other
 *  kind, whose name is cut from a text no tree is read of: `nameTreeKinds` in
 *  `packages/envoy/internal/dispatch/api/reference_targets.go`, whose kinds these are. A gone
 *  member carries no name, so it is demanded no tree. A kind the Go list gains or loses fails
 *  every recording that holds a member of it: a member of one of these kinds with a name and no
 *  tree, or a member of any other kind with one. */
export const TREE_PAIR_KINDS: Readonly<Record<string, readonly string[]>> = {
  "ReferenceTarget.name": ["constraint", "interaction", "lens", "lens_kind", "risk"],
};

/** The schema a pair names. */
export function pairSchema(pair: string): string {
  return pair.slice(0, pair.indexOf("."));
}

/** The field a pair names. */
export function pairField(pair: string): string {
  return pair.slice(pair.indexOf(".") + 1);
}

/**
 * The fields of a pair that a value of another kind also holds under the same name, each with
 * the properties of the contract whose type names a schema of its pair: the dashboard's own
 * words (a tab's, a menu item's or a filter's `label`, a picker row's `description`, the `name`
 * of a document, a project, a job or a group), and a field that schemas with no tree beside it
 * hold too and that the dashboard reads off them (the `answer` an ask's row holds as an object,
 * the `title` of an issue, an agent or a session, the `value` of a form or a block attribute, a
 * picker row's `words`, a check result's `verdict` of pass or fail, a reference question's
 * `reference`).
 *
 * Both tests read syntax or JSON and not the schema a value is, so each matches a read of one of
 * these fields to a schema of its pair through the property that reaches the value: an ask
 * option's `label` under `options`, a person's node's `title` under `rows`. A read of one reached
 * through no such property is no stored text. A read of any other field of a pair is matched to
 * every schema of the field's pairs, by its name alone. The dashboard's test holds each set here
 * to the holders it reads from the generated contract.
 */
export const TREE_HOLDERS: Readonly<Record<string, readonly string[]>> = {
  answer: ["asks", "entries"],
  description: ["options", "priorities"],
  label: ["options"],
  name: ["description_references", "linked_from", "links", "targets"],
  reference: ["constraints", "sources"],
  title: ["rows"],
  value: ["constraints"],
  verdict: ["lens", "lenses"],
  words: ["kind", "lens_kinds"],
};
