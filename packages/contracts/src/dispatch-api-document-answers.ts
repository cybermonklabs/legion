import type { DecisionBlockCheck } from "./dispatch-api.generated";
import type {
  Artifact,
  ArtifactBlock as ArtifactBlockV2,
  ArtifactVersionText as ArtifactVersionTextV2,
  BlockReferences,
  BlockTableCell as BlockTableCellV2,
  BlockTableRow as BlockTableRowV2,
  DocumentWriteAdvice as DocumentWriteAdviceV2,
  EditBlockPrecondition,
  TextAsk,
  Version,
  WriteRecipients,
} from "./dispatch-api-v2.generated";

export interface BlockTableCell extends BlockTableCellV2 {
  id: string;
}

export interface BlockTableRow extends BlockTableRowV2 {
  id: string;
  cells: BlockTableCell[] | null;
}

export interface BlockTable {
  rows: BlockTableRow[] | null;
}

export interface ArtifactBlock extends ArtifactBlockV2 {
  id: string;
  references: BlockReferences;
  token: string;
  table?: BlockTable;
}

export interface ArtifactText {
  asks?: TextAsk[];
  blocks?: ArtifactBlock[];
  delete_count?: number;
  markdown: string;
  markdown_tree?: ArtifactVersionTextV2["markdown_tree"];
  token: string;
  unsettled: boolean;
  version: number | null;
}

export interface ArtifactVersionText extends ArtifactVersionTextV2 {
  blocks?: ArtifactBlock[];
}

export interface DocumentWriteAdvice extends Omit<DocumentWriteAdviceV2, "decision_block_checks"> {
  decision_block_checks?: DecisionBlockCheck[];
}

export interface ArtifactUploadResponse {
  artifact: Artifact;
  version: Version;
  write_recipients?: WriteRecipients;
}

export interface EditArtifactResponse {
  applied: number;
  changed: boolean;
  lost_ops: number[] | null;
  token: string;
  unchanged_ops: number[] | null;
  unguarded_blocks?: EditBlockPrecondition[];
  version: Version | null;
  write_recipients?: WriteRecipients;
  written: string;
}

export interface DocumentReferenceSummary {
  id: string;
  kind: string;
  latest_version: number | null;
  name: string;
  project: string;
  slug: string;
}
