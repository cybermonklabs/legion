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
  type CurrentTextTree,
  ExternalLinkSchema,
} from "./dispatch-api-core";
import { AskApprovalDocumentSchema } from "./dispatch-api-documents";
import { IssueRoleHolderRecordSchema } from "./dispatch-api-issues";
import { ReplyBlockSchema } from "./dispatch-api-refs";
import { AgentInterruptNoAnswerResponseSchema } from "./dispatch-api-sessions";

/**
 * What holds the shapes the split owns to the shapes the server's document declares.
 *
 * The split exports these types from Zod schemas or, for the current text tree, from a
 * handwritten type. The comparison below keeps them aligned with the generated types.
 * A probe run once says nothing about the next regeneration: a field whose Go type changes is
 * rendered into `components` by `bun run gen:api` and leaves the schema beside it alone, and the
 * split would then read a shape the route table no longer answers with, with nothing to say so.
 *
 * This file is what says so. `scripts/gen-api.ts` renders the same list it filters the aliases by
 * into the generated module as `SplitOwnedSchemaName`. The mapping below answers that union with
 * each schema's reading or the handwritten `CurrentTextTree` type, which has no schema.
 * `Mutual` compares the readings in both directions at compile time, so `bunx tsc --noEmit` and
 * every package that builds against `@legion/contracts` fails on a regeneration that moves a shape.
 *
 * What the union cannot miss: a name the generator's table holds and the document declares is in
 * it by construction, since one list renders both the filtered aliases and the union. What it
 * misses is a name the table does not hold - a type written here beside a schema the document
 * also declares, with no entry in `OWNED_BY_THE_SPLIT` - which `dispatch-api.ts` refuses in its
 * own way, because the generated alias is then rendered too and one name cannot come from two
 * modules (`TS2308`). A name the table holds that the document does not declare is in neither the
 * aliases nor the union, and the mapping below then has a key the union does not carry, which
 * reds here.
 */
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
} satisfies Record<Exclude<SplitOwnedSchemaName, "CurrentTextTree">, z.ZodType>;

type WrittenSchemas = {
  [Name in keyof typeof OWNED_SCHEMAS]: z.output<(typeof OWNED_SCHEMAS)[Name]>;
} & {
  CurrentTextTree: CurrentTextTree;
};

// The split's tree is read-only, including its nested arrays. Compare the declared tree as
// read-only as well, without changing the shapes compared for the other split-owned names.
type ReadonlyTree<Tree> = Tree extends object
  ? { readonly [Key in keyof Tree]: ReadonlyTree<Tree[Key]> }
  : Tree;

/** `true` when each type carries the other, which is what makes two spellings one type here: a
 *  field one side alone declares, and a field whose type moves on one side, each break it. The
 *  tuples keep the comparison from distributing over a union member. */
type Mutual<Written, Declared> = [Written] extends [Declared]
  ? [Declared] extends [Written]
    ? true
    : false
  : false;

type OwnedAgreements = {
  [Name in SplitOwnedSchemaName]: Mutual<
    WrittenSchemas[Name],
    Name extends "CurrentTextTree"
      ? ReadonlyTree<components["schemas"][Name]>
      : components["schemas"][Name]
  >;
};

type EveryOwnedNameAgrees<Agreements extends Record<SplitOwnedSchemaName, true>> = Agreements;

export type OwnedNamesAgreeWithTheDocument = EveryOwnedNameAgrees<OwnedAgreements>;
