import type {
  Actor,
  ArtifactVersionText,
  DocumentWriteAdvice,
  DuplicateCandidate,
  EditBlockPrecondition,
  EditPreconditionCurrent,
  EditPreconditionMismatch,
  IssueDetails,
  ParentStatusConflictIssue,
  StatusChangeEntry,
  TargetCandidate,
  WriteAdvice,
} from "./dispatch-api.generated";
import type { DisplayTree } from "./dispatch-api-core";
import type { DispatchEvent } from "./dispatch-api-events";

export type Advised<T> = T & { readonly advice?: WriteAdvice };

export type DocumentAdvised<T> = T & { readonly advice?: DocumentWriteAdvice };

export interface UploadPrecondition {
  readonly document: string;
}

interface CreateArtifactOptions {
  readonly name: string;
  readonly summary?: string;
  readonly precondition?: UploadPrecondition;
  /** The document's count of deletes, as its text read answers `delete_count`, that the upload's
   *  content was made at; absent is 0. An upload over a document at another count is refused
   *  `409 DOCUMENT_DELETED_SINCE_READ` and stores nothing. */
  readonly delete_count?: number;
  readonly actor?: Actor;
}

export type CreateArtifactInput = CreateArtifactOptions &
  (
    | { readonly file: Blob; readonly content?: undefined }
    | { readonly content: string; readonly file?: undefined }
    | { readonly file?: undefined; readonly content?: undefined }
  );

export interface IssueRead {
  readonly issue: IssueDetails;
  readonly events: DispatchEvent[];
}

export interface ArtifactVersionBlob {
  readonly blob: Blob;
  readonly mime: string;
  readonly version: number;
}

export type ArtifactVersionContent = ArtifactVersionText | ArtifactVersionBlob;

export interface IDCandidate {
  readonly kind: "ask" | "comment" | "message" | "artifact" | "block";
  readonly id: string;
  readonly ref: string;
  readonly issue_key?: string;
  readonly document?: string;
  readonly first_line?: string;
  readonly first_line_tree?: DisplayTree;
  readonly edited_at?: string;
  readonly deleted_at?: string;
  readonly deleted_by?: Actor;
}

export interface DispatchServiceErrorShape {
  readonly error?: string;
  readonly code?: string;
  readonly candidates?: TargetCandidate[] | DuplicateCandidate[] | IDCandidate[];
  readonly current?: EditPreconditionCurrent;
  readonly mismatches?: EditPreconditionMismatch[];
  readonly unguarded_blocks?: EditBlockPrecondition[];
  readonly hint?: string;
  readonly issues?: ParentStatusConflictIssue[] | null;
  readonly changed?: StatusChangeEntry[] | null;
  /** On a `409 DOC_SCHEMA` of a document text read: the document's count of deletes, which a
   *  Dispatch older than the count does not answer. An upload that repairs the document names it
   *  as its `delete_count`. */
  readonly delete_count?: number;
}
