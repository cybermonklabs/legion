/**
 * The words an upload says where Dispatch gave none of its own, in one module that imports
 * nothing, so every surface that says them (`ArtifactUpload.tsx`) and a list of words that must
 * load where no component can, as the issue page's list does for a browser spec's Node loader,
 * read the one text.
 */

/** What an upload's refusal says where Dispatch gave no answer of its own (`uploadErrorMessage`). */
export const UPLOAD_FAILED_TEXT = "Could not upload the artifact.";

/** What a draft's upload the reader stopped is, and what it may have been, as its refusal says
 *  (`stoppedNote`). */
export const STOPPED_UPLOAD_WORDS = { made: "stored", what: "the upload" } as const;

export const FILE_UPLOADING_TEXT = "Uploading file…";
export const ARTIFACT_UPLOADING_TEXT = "Uploading artifact…";
/** The draft a draft's upload adds its reference to where the host names no other, and the
 *  document a picture pasted into its editor goes into. */
export const UPLOAD_DRAFT_INTO = "your message";
export const UPLOAD_DOCUMENT_INTO = "the document";

/** What a draft's upload that landed without its answer says of the draft `into`, whose
 *  reference it could not add. */
export function uploadReferenceNotAddedText(into: string): string {
  return `Its reference was not added to ${into}.`;
}

export const UPLOAD_STOPPED_ANEW =
  "Uploading the file again is a new upload, which Dispatch may store a second time.";

export const UPLOAD_LABEL = "Upload";
export const UPLOAD_CANCEL_LABEL = "Cancel";
export const UPLOAD_SUMMARY_LABEL = "Summary (optional)";

export function uploadWithoutAnswerSubject(label: string): string {
  return `The upload of ${label}`;
}

export function uploadBaseUnreadableText(reason: string): string {
  return `${UPLOAD_BASE_UNREADABLE_REFUSAL} ${reason}`;
}
/** What the row says when the document moved under an upload that named the version it was
 *  replacing. The server writes its own refusal for a caller holding the `dispatch` command,
 *  naming the command that reads the token and the argument that sends it; a person uploading
 *  here runs no command and pastes no token. Pressing Upload again reads the token afresh, so it
 *  names the version the document is at now - but reading what changed first is the point of the
 *  guard, which is why the row says to open the document rather than only to try again. */
export const UPLOAD_BASE_REFUSAL =
  "This document changed while you were uploading it. Open it to see what it says now, then upload again.";

/** What the row says when the upload named no version and Dispatch requires every replacement to
 *  name one (`400 PRECONDITION_REQUIRED`). It does not mean the document changed: the page names
 *  the version for every document whose token it could read, and ends an upload whose read
 *  failed, so what reaches this is an upload whose read found no document under the name while
 *  the server found one - a document created in the moment between that read and the post. */
export const UPLOAD_BASE_REQUIRED_REFUSAL =
  "The page could not say which text this upload replaces, and Dispatch requires it. Open the document to see what it says now, then upload again.";

/** What the row says when the version's token could not be read at all
 *  (`UploadBaseUnreadableError`), followed by what Dispatch said of that read where it answered
 *  at all. */
export const UPLOAD_BASE_UNREADABLE_REFUSAL =
  "Could not read the document this upload would replace, so nothing was uploaded.";
