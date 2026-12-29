import type { z } from "zod";
import type { components, SplitOwnedSchemaName } from "./dispatch-api.generated";
import {
  AskAnchorArtifactSchema,
  AskBlockArtifactSchema,
  AskOptionSchema,
  InboxDocumentSchema,
} from "./dispatch-api-asks";
import { SuggestionSchema } from "./dispatch-api-comments";
import {
  ActorOriginSchema,
  AnchorSchema,
  BlockPathEntrySchema,
  ExternalLinkSchema,
} from "./dispatch-api-core";
import { AskApprovalDocumentSchema } from "./dispatch-api-documents";
import { IssueRoleHolderRecordSchema } from "./dispatch-api-issues";
import { ReplyBlockSchema } from "./dispatch-api-refs";
import { AgentInterruptNoAnswerResponseSchema } from "./dispatch-api-sessions";

const OWNED_SCHEMAS = {
  ActorOrigin: ActorOriginSchema,
  AgentInterruptNoAnswerResponse: AgentInterruptNoAnswerResponseSchema,
  Anchor: AnchorSchema,
  AskAnchorArtifact: AskAnchorArtifactSchema,
  AskApprovalDocument: AskApprovalDocumentSchema,
  AskBlockArtifact: AskBlockArtifactSchema,
  AskOption: AskOptionSchema,
  BlockPathEntry: BlockPathEntrySchema,
  ExternalLink: ExternalLinkSchema,
  InboxDocument: InboxDocumentSchema,
  IssueRoleHolderRecord: IssueRoleHolderRecordSchema,
  ReplyBlock: ReplyBlockSchema,
  Suggestion: SuggestionSchema,
} satisfies Record<SplitOwnedSchemaName, z.ZodType>;

type Mutual<Written, Declared> = [Written] extends [Declared]
  ? [Declared] extends [Written]
    ? true
    : false
  : false;

type OwnedAgreements = {
  [Name in SplitOwnedSchemaName]: Mutual<
    z.output<(typeof OWNED_SCHEMAS)[Name]>,
    components["schemas"][Name]
  >;
};

type EveryOwnedNameAgrees<Agreements extends Record<SplitOwnedSchemaName, true>> = Agreements;

export type OwnedNamesAgreeWithTheDocument = EveryOwnedNameAgrees<OwnedAgreements>;
