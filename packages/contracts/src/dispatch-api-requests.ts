import type {
  DuplicateCandidate,
  IssueDetails,
  ParentStatusConflictIssue,
  StatusChangeEntry,
  WriteAdvice,
} from "./dispatch-api.generated";
import type { ArtifactVersionText, DocumentWriteAdvice } from "./dispatch-api-document-answers";
import type { DispatchEvent } from "./dispatch-api-events";
import type {
  Actor,
  Candidate,
  EditBlockPrecondition,
  EditPreconditionCurrent,
  EditPreconditionMismatch,
  TargetCandidate,
  Version,
} from "./dispatch-api-v2.generated";

export type Advised<T> = T & { readonly advice?: WriteAdvice };

export type DocumentAdvised<T> = T & { readonly advice?: DocumentWriteAdvice };

export interface UploadPrecondition {
  readonly document: string;
}

interface CreateArtifactOptions {
  readonly name: string;
  readonly summary?: string;
  readonly precondition?: UploadPrecondition;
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

export type ArtifactVersionContent = ArtifactVersionText | Version;

export interface IDCandidate extends Candidate {
  readonly kind: "ask" | "comment" | "message" | "artifact" | "block";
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
  readonly delete_count?: number;
}
