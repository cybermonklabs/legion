import { DISPATCH_FILE_PICKER_UPLOAD_SOURCE } from "@legion/contracts/dispatch-api-limits";
import { isPictureType, pictureCaptionText } from "@legion/contracts/dispatch-text-rules";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import {
  type ChangeEvent,
  type ClipboardEvent,
  type DragEvent,
  type ReactNode,
  type RefObject,
  useId,
  useRef,
  useState,
} from "react";

import {
  ApiError,
  type ArtifactOwner,
  api,
  isArtifactNotFound,
  isDocumentSchemaError,
  type WriteBounds,
  type WriteMethod,
} from "../../api/client";
import type { Artifact, Version } from "../../api/types";
import { ARM_ON_PRESS, useFocusPlace } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { calloutInfoBg, calloutInfoBorder } from "../../theme/classes";
import {
  dangerText,
  inputClasses,
  linkHoverText,
  linkText,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { loadedEngine } from "../refs/engine-state";
import { type MarkdownEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import { selectionMarkdown } from "../threads/selection-markdown";
import { retriesUnderItsKey, stoppedWriteNote } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { endedStopped, stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { STOPPED_UPLOAD_WORDS, UPLOAD_FAILED_TEXT } from "./upload-words";

/** Why a closed issue's Artifacts tab, or its document's repair, takes no upload: Dispatch refuses
 *  one until the issue is reopened. */
export const CLOSED_ISSUE_UPLOAD_REFUSAL = "This issue is closed. Reopen it to upload.";

export interface UploadResult {
  artifact: Artifact;
  version: Version;
}

type UploadSource = typeof DISPATCH_FILE_PICKER_UPLOAD_SOURCE;

/** The media type of `file` as Dispatch reads it: the server parses what the browser declared
 *  with `mime.ParseMediaType` (`artifactKind` in the server's `api/artifacts.go`), which drops
 *  the parameters and lowercases the type, so a browser's `text/markdown; charset=utf-8` is
 *  `text/markdown` there. A page comparing the raw string would read no base for a file the
 *  server stores as a document, and upload over that document naming nothing. */
function mediaTypeOf(file: File): string {
  return (file.type.split(";")[0] ?? "").trim().toLowerCase();
}

/** The name an upload is stored under: the one its surface fixes - a document's own name, so a
 *  repair replaces that document whatever the picked file is called - else the file's own. */
function uploadName(file: File, name: string | undefined): string {
  return name ?? (file.name || "artifact");
}

/**
 * The base one press of Upload sends: the token of the document it replaces, `undefined` where
 * there is none to name, or the failure the read of it ended with.
 *
 * It is read once, when the person chooses the file, and every attempt of that press sends this
 * one value. Dispatch's key covers the whole body, the `precondition` field included
 * (`bodyDigest` in the server's `api/request_keys.go`), so an attempt made again under the key
 * with a base read afresh would be answered `422 KEY_REUSED` rather than with what the first
 * attempt did.
 */
export type UploadBase = { readonly token: string | undefined } | { readonly unreadable: unknown };

/**
 * Reads the base for `file`'s upload to `owner`: the token of the live document the owner
 * already holds under the name this upload is stored as, through the route that resolves a slug
 * or a filename.
 *
 * Two answers mean there is no base to name, and no others: `404 ARTIFACT_NOT_FOUND`, where the
 * owner holds no document under that name and this upload is its first; and `409 DOC_SCHEMA`,
 * where the document's tree is outside the Proof schema, so it renders no markdown and has no
 * token, and an upload is the only way to repair it, which the server takes naming no base (the
 * repair exception in `docs.Service.ReplaceText`). Every other failure - the request never
 * reached Dispatch, the session lapsed, Dispatch answered a 5xx, or the name is one that more
 * than one document answers to (`400 ARTIFACT_REFERENCE_AMBIGUOUS`) - comes back as `unreadable`
 * and ends the upload (`UploadBaseUnreadableError`): the page does not know what it would be
 * replacing, and Dispatch refuses an upload over an existing document that names no base.
 *
 * Only a document has a base, and Dispatch decides that by the media type alone (`artifactKind`
 * in the server's `api/artifacts.go`: a `text/markdown` upload is a document and everything else
 * is a file or an image), so the name counts for nothing here and a base sent for anything else
 * is refused `400 INVALID_PRECONDITION`. A conversation holds files and images and no document
 * at all.
 */
export async function captureUploadBase(
  owner: ArtifactOwner,
  file: File,
  name?: string
): Promise<UploadBase> {
  if ("session" in owner || mediaTypeOf(file) !== "text/markdown") {
    return { token: undefined };
  }
  try {
    return { token: (await api.ownerArtifactText(owner, uploadName(file, name))).token };
  } catch (error) {
    if (isArtifactNotFound(error) || isDocumentSchemaError(error)) {
      return { token: undefined };
    }
    return { unreadable: error };
  }
}

/** What ends an upload whose base could not be read (`captureUploadBase`): nothing was sent, and
 *  the row says so. It is none of the failures a write is made again for (`retryAfter` in
 *  `features/writes/keyed-write.ts`), so the write ends on it at once rather than trying under
 *  its key. */
export class UploadBaseUnreadableError extends Error {
  constructor(cause: unknown) {
    super("the document this upload would replace could not be read", { cause });
    this.name = "UploadBaseUnreadableError";
  }
}

/** One attempt of `file`'s upload to `owner`, under the write's key (`bounds`), naming the base
 *  read for this press (`options.base`, from `captureUploadBase`). The base is read before the
 *  write rather than here, so every attempt under one key sends the same bytes. */
export async function uploadFile(
  owner: ArtifactOwner,
  file: File,
  options: { base: UploadBase; name?: string; summary?: string; uploadSource?: UploadSource },
  bounds: WriteBounds
): Promise<UploadResult> {
  if ("unreadable" in options.base) {
    throw new UploadBaseUnreadableError(options.base.unreadable);
  }
  const base = options.base.token;
  return api.uploadArtifact(
    owner,
    {
      file,
      name: uploadName(file, options.name),
      summary: options.summary,
      ...(base === undefined ? {} : { precondition: { document: base } }),
      uploadSource: options.uploadSource,
    },
    bounds
  );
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

// A refused upload is described by the server, which names the bound it hit: a markdown document
// is at most 1 MiB and any other file at most 25 MiB, so a 413 is not one message. The refusals
// about the version an upload replaces are the exception: the server writes those for the
// `dispatch` command and the dashboard says what they mean to a person. They are three
// sentences, not one - the document moved under the upload, the upload named no version where
// Dispatch requires one, and the token could not be read at all - and a person told the wrong
// one of those is told something untrue. An upload the reader stopped is no refusal: it may have
// been stored, and every surface says so, and what its control does with it, before it reads
// this (`stoppedNote` in `DraftUploadStatus`, `stoppedWriteNote` in `ArtifactUploadStatus`).
export function uploadErrorMessage(error: unknown): string {
  if (error instanceof UploadBaseUnreadableError) {
    const said = error.cause instanceof ApiError ? ` ${error.cause.message}` : "";
    return `${UPLOAD_BASE_UNREADABLE_REFUSAL}${said}`;
  }
  if (error instanceof ApiError) {
    if (error.code === "PRECONDITION_FAILED") {
      return UPLOAD_BASE_REFUSAL;
    }
    if (error.code === "PRECONDITION_REQUIRED") {
      return UPLOAD_BASE_REQUIRED_REFUSAL;
    }
    return error.message;
  }
  return UPLOAD_FAILED_TEXT;
}

/** The sentence a tab with no document of its own shows about the uploads that follow the one
 *  making it: such an upload replaces the whole document, and Dispatch takes it only where it
 *  names the version it replaces. `ReplacingUploadNote` is the only reader: the words are held
 *  to by that component's own case, and each tab's case asks only that the note is there. */
const REPLACING_UPLOAD_NOTE =
  "A later upload under that name replaces the document, so it names the token of the version it replaces";

/** `REPLACING_UPLOAD_NOTE` as an empty state shows it, with where that token is read: the Plan
 *  tab and the Verification tab render this one paragraph under the command that makes their
 *  document, so a person reads the same words on either. Each tab's case finds this paragraph
 *  by its test id, which is how it asks for the note without asking what it says. */
export function ReplacingUploadNote(): ReactNode {
  return (
    <p className="mt-3" data-testid="replacing-upload-note">
      {REPLACING_UPLOAD_NOTE}: add <code>--precondition-json</code> with the document token{" "}
      <code>dispatch doc-read</code> prints.
    </p>
  );
}

/** Refreshes the lists a write to `owner` adds a row to: an upload's, and a new document's.
 *  Answers when the owner's document list has been read again, or has failed to be: a removal
 *  waits on it, so its button stays held until that read takes the row away. */
export function refreshOwnerArtifacts(
  queryClient: QueryClient,
  owner: ArtifactOwner
): Promise<void> {
  if ("issue" in owner) {
    const list = queryClient.invalidateQueries({ queryKey: ["artifacts", owner.issue] });
    void queryClient.invalidateQueries({ queryKey: ["issue", owner.issue] });
    return list;
  }
  if ("project" in owner) {
    return queryClient.invalidateQueries({ queryKey: ["project", owner.project, "artifacts"] });
  }
  return queryClient.invalidateQueries({ queryKey: ["agent-artifacts", owner.session] });
}

/** `text` added to the end of a draft, a space apart from what is already there. */
export function appendToDraft(draft: string, text: string): string {
  return `${draft}${draft.length === 0 || /\s$/.test(draft) ? "" : " "}${text}`;
}

/**
 * What an uploaded file adds to its draft. A picture (a PNG, JPEG, GIF or WebP by the browser's
 * reading of its type, the four kinds the server stores as a picture and a model is shown) is a
 * picture captioned with the file's name and addressed by its own reference at the version the
 * upload created, as the one serializer (`engine`) writes it -
 * `![shot.png](dispatch://CORE-1/artifact/shot-png@v1)` - so the picture is part of what is sent
 * and shows wherever the text renders. Any other file, an SVG included, is its plain reference.
 * Undefined for a picture while no engine has loaded, which the caller awaits.
 */
export function uploadedFileText(
  engine: MarkdownEngine | undefined,
  owner: ArtifactOwner,
  file: File,
  { artifact, version }: UploadResult
): string | undefined {
  const pinned = isPictureType(file.type) ? version.number : undefined;
  const route: DispatchReferenceRoute =
    "issue" in owner
      ? { key: owner.issue, kind: "artifact", slug: artifact.slug }
      : "project" in owner
        ? { kind: "document", project: owner.project, slug: artifact.slug }
        : { kind: "agent-artifact", session: owner.session, slug: artifact.slug };
  if (pinned === undefined) {
    return buildDispatchReference(route);
  }
  if (engine === undefined) return undefined;
  // The caption is the file's name as one line of words (`pictureCaptionText`); the serializer
  // writes the escapes its Markdown needs.
  const picture = {
    attrs: {
      alt: pictureCaptionText(file.name || artifact.name),
      src: buildDispatchReference({ ...route, version: pinned }),
    },
    type: "image",
  };
  return selectionMarkdown(engine, [{ content: [picture], type: "paragraph" }]);
}

/** Files selected, pasted or dropped into a draft's field, each uploaded and its text added to
 *  the draft the caller names (`Draft`) where a host draws one field for one draft after another,
 *  and the field's own where it names none. */
export interface DraftUpload<Draft = void> {
  /** Uploads the files a paste holds to `owner`, in place of the paste, and adds their text to
   *  `draft`; a paste of text alone is left to the field. */
  paste(event: ClipboardEvent<HTMLElement>, owner: ArtifactOwner, draft: Draft): void;
  /** Uploads the files a drop holds to `owner`, in place of the drop, and adds their text to
   *  `draft`. */
  drop(event: DragEvent<HTMLElement>, owner: ArtifactOwner, draft: Draft): void;
  /** Uploads files whose event the host already handled. */
  take(files: readonly File[], owner: ArtifactOwner, draft: Draft): void;
  /** Uploads the selected files to `owner`, adds their text to `draft`, and resets the picker. */
  selectFiles(event: ChangeEvent<HTMLInputElement>, owner: ArtifactOwner, draft: Draft): void;
  /** Uploads still out. */
  pending: number;
  error: unknown;
  /** The method of the newest upload's request where the reader stopped it
   *  (`KeyedWriteResult.method`). */
  method: WriteMethod | undefined;
  isError: boolean;
  isPending: boolean;
  /** The name of the last file Dispatch stored with no answer to give for it, so its reference
   *  could not be added to the draft; null otherwise. */
  madeUnanswered: string | null;
  /** The draft the newest press was made for, which the refusal on screen is about and to which
   *  Retry adds the file's text (`retry`); undefined before any press. */
  refusedDraft: Draft | undefined;
  /** Uploads the last refused file again, to the same owner and for the same draft. Where that
   *  refusal is one the reader stopped, the press behind it may have reached Dispatch, so this
   *  makes that press again, base and all, under its key.
   *  Dispatch answers with what the first press did rather than storing the file a second time.
   *  Several files are several presses at once, and the reader can stop more than one
   *  of them, so the press made again is the one of the file whose refusal is on screen
   *  (`stopped`), never whichever press stopped last. Where Dispatch itself decided the refusal,
   *  that file has no stopped press: it is sent afresh, its base read again and the press under a
   *  key of its own, which is what a refusal Dispatch decided asks for. */
  retry(): void;
}

interface DraftUploadCounter<Draft> {
  readonly pending: number;
  /** Counts uploads out for `draft`, the draft their press carries. */
  add(count: number, draft: Draft): void;
  /** Finishes one upload and adds its reference to the draft when Dispatch returns one. */
  settle(reference: string | undefined, draft: Draft): void;
}

/** Uploads into a draft whose pending count belongs to this hook. */
export function useDraftUpload<Draft = void>(
  insert: (reference: string, draft: Draft) => void
): DraftUpload<Draft> {
  const [pending, setPending] = useState(0);
  return useDraftUploadWithCounter<Draft>({
    add: (count) => setPending((current) => current + count),
    pending,
    settle: (reference, draft) => {
      if (reference !== undefined) insert(reference, draft);
      setPending((current) => current - 1);
    },
  });
}

/**
 * Uploads into a draft whose caller owns the pending count.
 *
 * The owner and draft travel with the press. TanStack can give a pending mutation a later
 * render's callbacks, but the reference and refreshed lists still belong to the original owner
 * and draft. The base (`captureUploadBase`) stays with the press for retries under its key.
 * The picker marker stays with the file, owner and draft through both kinds of Retry.
 */
export function useDraftUploadWithCounter<Draft = void>({
  add,
  pending,
  settle,
}: DraftUploadCounter<Draft>): DraftUpload<Draft> {
  const queryClient = useQueryClient();
  const retryGuard = useSubmitGuard();
  // Each file is one write under a key of its own, its refusal shown here beside the draft, and
  // its file kept across a reload with it.
  const upload = useKeyedWrite<
    UploadResult,
    {
      base: UploadBase;
      draft: Draft;
      file: File;
      owner: ArtifactOwner;
      uploadSource?: UploadSource;
    }
  >({
    method: "POST",
    write: ({ base, file, owner, uploadSource }, bounds) =>
      uploadFile(owner, file, { base, uploadSource }, bounds),
    file: ({ file }) => file,
    inline: true,
    label: ({ file }) => `Upload of ${file.name || "a file"}`,
    // Refresh the list even when Dispatch stored the file but returned no reference.
    onSuccess: (_landed, { owner }) => {
      void refreshOwnerArtifacts(queryClient, owner);
    },
    onSettled: (landed, _error, { draft, file, owner }) => {
      if (!landed) {
        settle(undefined, draft);
      } else {
        const result = landed;
        const text = uploadedFileText(loadedEngine(), owner, file, result);
        if (text !== undefined) {
          settle(text, draft);
        } else {
          // A picture is written by the one serializer: the draft keeps its text, and the upload
          // counts as out, until the engine has loaded.
          void warmMarkdownRenderer().then(
            () => settle(uploadedFileText(loadedEngine(), owner, file, result), draft),
            (error: unknown) => {
              console.error(
                "The Markdown engine did not load to write the uploaded picture",
                error
              );
              settle(undefined, draft);
            }
          );
        }
      }
      retryGuard.release();
    },
  });
  // Count the whole batch before reading the first base. Read each base before making its
  // press so the writes start in the order the files were accepted.
  const send = async (
    files: readonly File[],
    owner: ArtifactOwner,
    draft: Draft,
    uploadSource?: UploadSource
  ): Promise<void> => {
    add(files.length, draft);
    for (const file of files) {
      const base = await captureUploadBase(owner, file);
      upload.mutate({ base, draft, file, owner, uploadSource });
    }
  };
  const take = (
    files: readonly File[],
    owner: ArtifactOwner,
    draft: Draft,
    uploadSource?: UploadSource
  ) => {
    upload.forgetUnanswered();
    void send(files, owner, draft, uploadSource);
  };
  const receive = (
    files: FileList | null,
    owner: ArtifactOwner,
    draft: Draft,
    uploadSource?: UploadSource
  ): boolean => {
    if (files === null || files.length === 0) return false;
    // Copy the files before a chooser resets or a clipboard or drop event ends.
    take([...files], owner, draft, uploadSource);
    return true;
  };
  return {
    drop: (event, owner, draft) => {
      if (receive(event.dataTransfer.files, owner, draft)) event.preventDefault();
    },
    error: upload.error,
    isError: upload.isError,
    isPending: upload.isPending,
    madeUnanswered:
      upload.unanswered === undefined ? null : upload.unanswered.variables.file.name || "the file",
    method: upload.method,
    paste: (event, owner, draft) => {
      if (receive(event.clipboardData.files, owner, draft)) event.preventDefault();
    },
    pending,
    refusedDraft: upload.variables?.draft,
    retry: () => {
      const last = upload.variables;
      if (last === undefined) {
        return;
      }
      retryGuard.guard(() => {
        // The refusal on screen is the newest press's, which is not always the press the reader
        // stopped last, so match this press's exact variables, including its owner, draft and
        // picker marker. A refusal Dispatch decided has no stopped press of its own to make again.
        const stopped = retriesUnderItsKey(upload.error ?? undefined)
          ? upload.stopped((variables) => variables === last)
          : undefined;
        if (stopped === undefined) {
          void send([last.file], last.owner, last.draft, last.uploadSource);
          return;
        }
        // The very same press, base and all: nothing is read for it, so the write counts as
        // pending from here, as `send` counts one of its own.
        add(1, last.draft);
        upload.again(stopped);
      });
    },
    selectFiles: (event, owner, draft) => {
      const input = event.currentTarget;
      receive(input.files, owner, draft, DISPATCH_FILE_PICKER_UPLOAD_SOURCE);
      input.value = "";
    },
    take,
  };
}

/** `Uploading file…` while any of a draft's uploads is out, and a refused one's reason with its
 *  Retry, which makes a press the reader stopped again (`DraftUpload.retry`). A host that says
 *  the refusal in words of its own leaves it out here (`showRefusal`): the composer does while the
 *  draft the refused press went into lives at another owner than the one it shows, where a Retry
 *  would add the file's reference to the wrong message. */
export function DraftUploadStatus<Draft>({
  into = "your message",
  offerRetry = true,
  showRefusal = true,
  upload,
}: {
  into?: string;
  offerRetry?: boolean;
  showRefusal?: boolean;
  upload: DraftUpload<Draft>;
}): ReactNode {
  return (
    <>
      {upload.pending > 0 ? (
        <p className={`text-sm ${textMutedOnSurfaceMuted}`} role="status">
          Uploading file…
        </p>
      ) : null}
      {showRefusal && upload.isError ? (
        <QueryError
          message={
            stoppedNote(upload, STOPPED_UPLOAD_WORDS.what, STOPPED_UPLOAD_WORDS.made) ??
            uploadErrorMessage(upload.error)
          }
          onRetry={offerRetry ? upload.retry : undefined}
          retrying={upload.isPending}
        />
      ) : null}
      {upload.madeUnanswered === null ? null : (
        <LandedWithoutAnswer what={`The upload of ${upload.madeUnanswered}`}>
          Its reference was not added to {into}.
        </LandedWithoutAnswer>
      )}
    </>
  );
}

interface ArtifactDropTarget {
  isDragging: boolean;
  onDragLeave(): void;
  onDragOver(event: DragEvent<HTMLElement>): void;
  onDrop(event: DragEvent<HTMLElement>): void;
}

export interface ArtifactUpload {
  /** Discards the staged file, its summary and the base read for it. */
  cancel(): void;
  /** Uploads the staged file, under the base read when it was chosen. A press that follows a
   *  press Dispatch decided reads the base again: the person has read what the document says
   *  now, so their next press names what it says now. A press of the file a press the reader
   *  stopped carried is that press made again, as it stands, so Dispatch answers it under the
   *  first's key rather than writing a second version of the document. */
  confirm(): void;
  dropTarget: ArtifactDropTarget;
  error: unknown;
  fileInputRef: RefObject<HTMLInputElement | null>;
  isError: boolean;
  isPending: boolean;
  /** The name of the last file Dispatch stored with no answer to give for it; null otherwise. */
  madeUnanswered: string | null;
  /** The method of the newest upload's request where the reader stopped it
   *  (`KeyedWriteResult.method`). */
  method: WriteMethod | undefined;
  openPicker(): void;
  pendingFile: File | null;
  /** Why no file can be uploaded here - its issue is closed - or null while one can. */
  refusal: string | null;
  /** The file the newest press sent, which the refusal on screen is about; undefined before any
   *  press. Upload makes that press again while it is the staged file (`confirm`). */
  refusedFile: File | undefined;
  selectFile(event: ChangeEvent<HTMLInputElement>): void;
  setSummary(value: string): void;
  /** What the summary field shows: the words typed into it, or, while a stopped press of the
   *  staged file is held, the summary that press sent (`summaryHeld`). */
  summary: string;
  /** Whether the summary field shows a stopped press's summary, which it takes no edit to:
   *  Upload makes that press again as it stands. */
  summaryHeld: boolean;
}

/** What one press of Upload sends, every field of its body the row could change after it: the
 *  key covers the whole body, so the press made again under that key sends these as they were
 *  when it was made, not what the summary field or the document's name says by then. */
interface UploadPress {
  base: UploadBase;
  file: File;
  name: string | undefined;
  summary: string | undefined;
}

/**
 * The one artifact upload: a picked or dropped file either uploads at once (`immediate`, the
 * project Documents list) or is staged until `confirm` (the Artifacts tab's row, whose summary
 * field appears once there is something to summarize and whose "Cancel" discards the pick).
 * `name` uploads every file under that document name, replacing that document, rather than under
 * the picked file's own name. Success invalidates the owner's artifact list and, for an issue, the
 * issue itself. With a `refusal` - the issue is closed - nothing can be picked or dropped, so no
 * upload starts that Dispatch would refuse, and the row says why on its Upload control.
 *
 * The base a replacement names is read when the file is chosen (`captureUploadBase`), and one
 * press sends that one value however many attempts it takes. So the window this upload guards
 * runs from the choice to the post: a write landing in it is refused rather than written over,
 * and a change made before the file was chosen is replaced with no refusal.
 */
export function useArtifactUpload(
  owner: ArtifactOwner,
  {
    immediate = false,
    name,
    refusal = null,
  }: { immediate?: boolean; name?: string; refusal?: string | null } = {}
): ArtifactUpload {
  const queryClient = useQueryClient();
  const fileInputRef = useRef<HTMLInputElement>(null);
  const [pendingFile, setPendingFile] = useState<File | null>(null);
  const [summary, setSummary] = useState("");
  const [isDragging, setIsDragging] = useState(false);
  /** The base read when the staged file was chosen, for the press that sends it to take. */
  const chosenBase = useRef<Promise<UploadBase> | undefined>(undefined);
  // One press per answer: `confirm` reads the base before it mutates, so a second click within
  // that read would be a second upload, which `isPending` is too late to hold.
  const pressGuard = useSubmitGuard();
  const upload = useKeyedWrite<UploadResult, UploadPress>({
    method: "POST",
    write: ({ base, file, name, summary }, bounds) =>
      uploadFile(owner, file, { base, name, summary }, bounds),
    file: ({ file }) => file,
    inline: true,
    label: ({ file }) => `Upload of ${file.name || "a file"}`,
    onSettled: () => pressGuard.release(),
    onSuccess: (result) => {
      // Stored either way: the staged file and its summary go, so a second press sends nothing;
      // with no answer to give, the row says so (`upload.unanswered`).
      setPendingFile(null);
      setSummary("");
      void refreshOwnerArtifacts(queryClient, owner);
      if (result !== null) {
        void queryClient.invalidateQueries({ queryKey: ["artifact", result.artifact.id] });
      }
    },
  });
  // While a stopped press of the staged file is held, the summary field shows the summary that
  // press sent and takes no edit, and keeps those words once Upload makes the press again: the
  // press goes as it stands and its landing clears the field, so words typed meanwhile would be
  // sent nowhere and lost without a word.
  const held =
    pendingFile === null
      ? undefined
      : upload.stopped((variables) => variables.file === pendingFile);
  /** A press of `file` with what the row holds now: the document name it goes under and the
   *  summary in the field. Both ride in the press, so the press made again sends them as they
   *  were, however the field or the document's name has changed since. */
  const send = async (file: File, base: UploadBase | Promise<UploadBase>): Promise<void> => {
    const said = summary.trim();
    upload.mutate({ base: await base, file, name, summary: said === "" ? undefined : said });
  };
  const receive = (file: File | undefined) => {
    if (file === undefined || refusal !== null) {
      return;
    }
    upload.forgetUnanswered();
    const base = captureUploadBase(owner, file, name);
    if (immediate) {
      void send(file, base);
    } else {
      chosenBase.current = base;
      setPendingFile(file);
    }
  };

  return {
    cancel: () => {
      chosenBase.current = undefined;
      setPendingFile(null);
      setSummary("");
    },
    confirm: () => {
      const file = pendingFile;
      if (file === null) {
        return;
      }
      pressGuard.guard(() => {
        // The press the reader stopped may have reached Dispatch, which answers its key with
        // what it did there - but only while the two send the same bytes, since the key covers
        // the whole body, the `precondition` field included (`bodyDigest` in the server's
        // `api/request_keys.go`). So a press of the staged file a stopped press sent is this
        // row's Retry of that press: it takes the handle the hook gives for the press that sent
        // that very file and makes that press again as it stands (`again`), its base and its
        // summary as it sent them, where a `mutate` would be a press of its own under a key of
        // its own. A press of another file finds no such press and is one of its own: it takes
        // the base read when that file was chosen, or reads the token the document is at now.
        const stopped = upload.stopped((variables) => variables.file === file);
        const chosen = chosenBase.current;
        chosenBase.current = undefined;
        if (stopped !== undefined) {
          setSummary(stopped.variables.summary ?? "");
          upload.again(stopped);
          return;
        }
        void send(file, chosen ?? captureUploadBase(owner, file, name));
      });
    },
    dropTarget: {
      isDragging,
      onDragLeave: () => setIsDragging(false),
      onDragOver: (event) => {
        event.preventDefault();
        setIsDragging(true);
      },
      onDrop: (event) => {
        event.preventDefault();
        setIsDragging(false);
        receive(event.dataTransfer.files[0]);
      },
    },
    error: upload.error,
    fileInputRef,
    isError: upload.isError,
    isPending: upload.isPending,
    madeUnanswered:
      upload.unanswered === undefined
        ? null
        : (upload.unanswered.variables.name ??
          (upload.unanswered.variables.file.name || "the file")),
    method: upload.method,
    openPicker: () => {
      if (refusal === null) fileInputRef.current?.click();
    },
    pendingFile,
    refusal,
    refusedFile: upload.variables?.file,
    selectFile: (event) => {
      receive(event.target.files?.[0]);
      event.target.value = "";
    },
    setSummary,
    summary: held === undefined ? summary : (held.variables.summary ?? ""),
    summaryHeld: held !== undefined,
  };
}

/** The upload control of a strip: its button, with its refusal on a line of its own where it
 *  carries one, and, while a file is staged, that file's name, its summary and the two presses
 *  that store or discard it (`ArtifactUploadStaging`). */
export function ArtifactUploadRow({ upload }: { readonly upload: ArtifactUpload }): ReactNode {
  const ownRefusalId = useId();
  if (upload.pendingFile !== null) return <ArtifactUploadStaging upload={upload} />;
  return (
    // The host owns the box this sits in - a document's repair upload - so the row carries no
    // divider of its own: idle it is one button, staging a file it takes the line.
    <div className="flex min-w-0 shrink-0 flex-wrap items-center gap-2">
      <RefusableButton
        className="min-h-11 shrink-0"
        look="secondary-compact"
        onPress={upload.openPicker}
        refusal={upload.refusal}
        refusalShownBy={upload.refusal === null ? undefined : ownRefusalId}
      >
        Upload
      </RefusableButton>
      {upload.refusal === null ? null : (
        <span className={`text-xs ${textMutedOnSurface}`} id={ownRefusalId}>
          {upload.refusal}
        </span>
      )}
      <ArtifactUploadStatus upload={upload} />
    </div>
  );
}

/** A staged file - its name, its summary and the two presses that store or discard it - and what
 *  became of the last upload (`ArtifactUploadStatus`), on a line of their own: under the
 *  Artifacts tab's control bar, whose **Upload** action picks the file, or in place of
 *  `ArtifactUploadRow`'s button. Nothing is drawn while no file is staged and no upload has
 *  anything to say. The two presses are held while the upload is out (`heldPress`).
 *
 *  The line goes with the focus it holds when its Upload lands or its Cancel discards the file,
 *  and it hands that focus to what `handBack` names (`useFocusPlace`): the Artifacts tab's
 *  **Upload**, drawn again in the bar by the same commit, or **More** where the bar holds its
 *  actions there, so a keyboard reader is back on the control that stages the next file rather
 *  than on the page's body. A press inside the line arms that hand-off at its root
 *  (`armOnPress`), so only the reader's own press moves the focus. In `ArtifactUploadRow` the
 *  line goes with the component, and the row's own button takes its place. */
export function ArtifactUploadStaging({
  handBack,
  upload,
}: {
  /** The control that takes the focus the line goes with, or null where none is drawn. */
  readonly handBack?: () => HTMLElement | null;
  readonly upload: ArtifactUpload;
}): ReactNode {
  const line = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    () => line.current,
    () => handBack?.() ?? null
  );
  const status = <ArtifactUploadStatus upload={upload} />;
  if (upload.pendingFile === null) return status;
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of the line took the focus, for the hand-off when a commit takes the line away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside the line (`armOnPress`), so the line needs no role of its own.
    <div
      className="flex w-full min-w-0 flex-wrap items-center gap-2"
      {...ARM_ON_PRESS}
      onFocus={noteFocus}
      ref={line}
    >
      <span className={`min-w-0 truncate text-sm ${textMutedOnSurface}`}>
        {upload.pendingFile.name}
      </span>
      <input
        aria-label="Summary (optional)"
        className={`min-h-11 min-w-40 flex-1 rounded-lg border px-3 py-2 text-sm outline-none ${inputClasses(true)}`}
        disabled={upload.summaryHeld}
        onChange={(event) => upload.setSummary(event.target.value)}
        placeholder="Summary (optional)"
        value={upload.summary}
      />
      <button
        className={`min-h-11 shrink-0 rounded-lg border px-3 py-2 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
        {...heldPress(upload.isPending, upload.confirm)}
        type="button"
      >
        Upload
      </button>
      <button
        className={`min-h-11 shrink-0 text-sm font-medium ${linkText} ${linkHoverText}`}
        {...heldPress(upload.isPending, upload.cancel)}
        type="button"
      >
        Cancel
      </button>
      {status}
    </div>
  );
}

/** "Uploading artifact…" while in flight, else the upload error, else nothing. A press the reader
 *  stopped is made again by Upload while its file is the staged one (`confirm`); any other file,
 *  or the same one picked again, is a press of its own. */
export function ArtifactUploadStatus({ upload }: { upload: ArtifactUpload }): ReactNode {
  if (upload.isPending) {
    return (
      <p className={`w-full text-sm ${textMutedOnSurface}`} role="status">
        Uploading artifact…
      </p>
    );
  }
  if (upload.isError) {
    const staged = upload.pendingFile !== null && upload.pendingFile === upload.refusedFile;
    const stopped = endedStopped(upload)
      ? stoppedWriteNote(
          "the upload",
          "stored",
          staged
            ? { again: "Upload", method: upload.method, stopped: upload.error }
            : {
                anew: "Uploading the file again is a new upload, which Dispatch may store a second time.",
              }
        )
      : undefined;
    return (
      <p className={`w-full text-sm ${dangerText}`} role="alert">
        {stopped ?? uploadErrorMessage(upload.error)}
      </p>
    );
  }
  if (upload.madeUnanswered !== null) {
    return (
      <div className="w-full">
        <LandedWithoutAnswer what={`The upload of ${upload.madeUnanswered}`} />
      </div>
    );
  }
  return null;
}

/** The two ways to hand `upload` a file: a drop anywhere over `children`, and the one hidden
 * `Upload artifact` file input that the host's picker button opens through `openPicker`. While the
 * upload is refused the input is disabled, so no key opens a chooser whose file would be ignored. */
export function ArtifactDropZone({
  children,
  upload,
}: {
  children: ReactNode;
  upload: ArtifactUpload;
}): ReactNode {
  const { dropTarget } = upload;
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: a passive drag-and-drop surface — the host's own picker button remains the keyboard-reachable way to add a file.
    <div
      className={`rounded-lg ${
        dropTarget.isDragging ? `border border-dashed ${calloutInfoBorder} ${calloutInfoBg}` : ""
      }`}
      onDragLeave={dropTarget.onDragLeave}
      onDragOver={dropTarget.onDragOver}
      onDrop={dropTarget.onDrop}
    >
      {children}
      <input
        aria-label="Upload artifact"
        className="sr-only left-0"
        disabled={upload.refusal !== null}
        onChange={upload.selectFile}
        ref={upload.fileInputRef}
        type="file"
      />
    </div>
  );
}
