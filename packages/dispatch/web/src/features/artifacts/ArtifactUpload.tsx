import { DISPATCH_FILE_PICKER_UPLOAD_SOURCE } from "@legion/contracts/dispatch-api-limits";
import { isPictureType, pictureCaption } from "@legion/contracts/dispatch-text-rules";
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
import {
  ARM_ON_PRESS,
  pressOfWrite,
  useFocusPlace,
  type WritePress,
} from "../../components/focus-place";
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
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import { retriesUnderItsKey, stoppedWriteNote } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { endedStopped, stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { STOPPED_UPLOAD_WORDS, UPLOAD_FAILED_TEXT } from "./upload-words";

export const CLOSED_ISSUE_UPLOAD_REFUSAL = "This issue is closed. Reopen it to upload.";

export interface UploadResult {
  artifact: Artifact;
  version: Version;
}

type UploadSource = typeof DISPATCH_FILE_PICKER_UPLOAD_SOURCE;

function mediaTypeOf(file: File): string {
  return (file.type.split(";")[0] ?? "").trim().toLowerCase();
}

function uploadName(file: File, name: string | undefined): string {
  return name ?? (file.name || "artifact");
}

/**
 * there is none to name, with the document's count of deletes the same read answered
 * (`deleteCount`, `undefined` where it answered none); or the failure the read of it ended with.
 *
 * one value. Dispatch's key covers the whole body, the `precondition` and `delete_count` fields
 * included (`bodyDigest` in the server's `api/request_keys.go`), so an attempt made again under
 * the key with a base read afresh would be answered `422 KEY_REUSED` rather than with what the
 * first attempt did.
 */
export type UploadBase =
  | { readonly token: string | undefined; readonly deleteCount: number | undefined }
  | { readonly unreadable: unknown };

/**
 * Reads the base for `file`'s upload to `owner`: the token and the count of deletes of the live
 * document the owner already holds under the name this upload is stored as, through the route
 * that resolves a slug or a filename.
 *
 * repair exception in `docs.Service.ReplaceText`). That refusal answers the document's count of
 * deletes in its body, which the repair sends; a server of the build before the count answers
 * none. Every other failure - the request never reached Dispatch, the session lapsed, Dispatch
 * answered a 5xx, or the name is one that more than one document answers to
 * (`400 ARTIFACT_REFERENCE_AMBIGUOUS`) - comes back as `unreadable` and ends the upload
 * (`UploadBaseUnreadableError`): the page does not know what it would be replacing, and Dispatch
 * refuses an upload over an existing document that names no base.
 *
 */
export async function captureUploadBase(
  owner: ArtifactOwner,
  file: File,
  name?: string
): Promise<UploadBase> {
  if ("session" in owner || mediaTypeOf(file) !== "text/markdown") {
    return { deleteCount: undefined, token: undefined };
  }
  try {
    const text = await api.ownerArtifactText(owner, uploadName(file, name));
    return { deleteCount: text.delete_count, token: text.token };
  } catch (error) {
    if (isArtifactNotFound(error)) {
      return { deleteCount: undefined, token: undefined };
    }
    if (error instanceof ApiError && isDocumentSchemaError(error)) {
      const count = error.body.delete_count;
      return { deleteCount: typeof count === "number" ? count : undefined, token: undefined };
    }
    return { unreadable: error };
  }
}

export class UploadBaseUnreadableError extends Error {
  constructor(cause: unknown) {
    super("the document this upload would replace could not be read", { cause });
    this.name = "UploadBaseUnreadableError";
  }
}

export async function uploadFile(
  owner: ArtifactOwner,
  file: File,
  options: { base: UploadBase; name?: string; summary?: string; uploadSource?: UploadSource },
  bounds: WriteBounds
): Promise<UploadResult> {
  if ("unreadable" in options.base) {
    throw new UploadBaseUnreadableError(options.base.unreadable);
  }
  const { deleteCount, token } = options.base;
  return api.uploadArtifact(
    owner,
    {
      delete_count: deleteCount,
      file,
      name: uploadName(file, options.name),
      summary: options.summary,
      ...(token === undefined ? {} : { precondition: { document: token } }),
      uploadSource: options.uploadSource,
    },
    bounds
  );
}

export const UPLOAD_BASE_REFUSAL =
  "This document changed while you were uploading it. Open it to see what it says now, then upload again.";

export const UPLOAD_BASE_REQUIRED_REFUSAL =
  "The page could not say which text this upload replaces, and Dispatch requires it. Open the document to see what it says now, then upload again.";

export const UPLOAD_BASE_UNREADABLE_REFUSAL =
  "Could not read the document this upload would replace, so nothing was uploaded.";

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

const REPLACING_UPLOAD_NOTE =
  "A later upload under that name replaces the document, so it names the token of the version it replaces";

export function ReplacingUploadNote(): ReactNode {
  return (
    <p className="mt-3" data-testid="replacing-upload-note">
      {REPLACING_UPLOAD_NOTE}: add <code>--precondition-json</code> with the document token{" "}
      <code>dispatch doc-read</code> prints.
    </p>
  );
}

export function refreshOwnerArtifacts(
  queryClient: QueryClient,
  owner: ArtifactOwner
): Promise<void> {
  if ("issue" in owner) {
    return Promise.all([
      queryClient.invalidateQueries({ queryKey: ["artifacts", owner.issue] }),
      queryClient.invalidateQueries({ queryKey: ["issue", owner.issue] }),
    ]).then(() => undefined);
  }
  if ("project" in owner) {
    return queryClient.invalidateQueries({ queryKey: ["project", owner.project, "artifacts"] });
  }
  return queryClient.invalidateQueries({ queryKey: ["agent-artifacts", owner.session] });
}

export function uploadedFileText(
  owner: ArtifactOwner,
  file: File,
  { artifact, version }: UploadResult
): string {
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
  const caption = pictureCaption(file.name || artifact.name);
  return `![${caption}](${buildDispatchReference({ ...route, version: pinned })})`;
}

export interface DraftUpload<Draft = void> {
  paste(event: ClipboardEvent<HTMLElement>, owner: ArtifactOwner, draft: Draft): void;
  drop(event: DragEvent<HTMLElement>, owner: ArtifactOwner, draft: Draft): void;
  take(files: readonly File[], owner: ArtifactOwner, draft: Draft): void;
  selectFiles(event: ChangeEvent<HTMLInputElement>, owner: ArtifactOwner, draft: Draft): void;
  pending: number;
  error: unknown;
  method: WriteMethod | undefined;
  isError: boolean;
  isPending: boolean;
  madeUnanswered: string | null;
  refusedDraft: Draft | undefined;
  retry(): void;
}

interface DraftUploadCounter<Draft> {
  readonly pending: number;
  add(count: number, draft: Draft): void;
  settle(reference: string | undefined, draft: Draft): void;
}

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

export function useDraftUploadWithCounter<Draft = void>({
  add,
  pending,
  settle,
}: DraftUploadCounter<Draft>): DraftUpload<Draft> {
  const queryClient = useQueryClient();
  const retryGuard = useSubmitGuard();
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
    onSuccess: (_landed, { owner }) => {
      void refreshOwnerArtifacts(queryClient, owner);
    },
    onSettled: (landed, _error, { draft, file, owner }) => {
      settle(landed ? uploadedFileText(owner, file, landed) : undefined, draft);
      retryGuard.release();
    },
  });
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
        const stopped = retriesUnderItsKey(upload.error ?? undefined)
          ? upload.stopped((variables) => variables === last)
          : undefined;
        if (stopped === undefined) {
          void send([last.file], last.owner, last.draft, last.uploadSource);
          return;
        }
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
  cancel(): void;
  confirm(): void;
  dropTarget: ArtifactDropTarget;
  error: unknown;
  fileInputRef: RefObject<HTMLInputElement | null>;
  isError: boolean;
  isPending: boolean;
  madeUnanswered: string | null;
  method: WriteMethod | undefined;
  openPicker(): void;
  pendingFile: File | null;
  refusal: string | null;
  refusedFile: File | undefined;
  selectFile(event: ChangeEvent<HTMLInputElement>): void;
  setSummary(value: string): void;
  summary: string;
  summaryHeld: boolean;
}

interface UploadPress {
  base: UploadBase;
  file: File;
  name: string | undefined;
  summary: string | undefined;
}

export function useArtifactUpload(
  owner: ArtifactOwner,
  {
    immediate = false,
    name,
    onReplaced,
    refusal = null,
  }: {
    immediate?: boolean;
    name?: string;
    onReplaced?: (press: WritePress) => Promise<void>;
    refusal?: string | null;
  } = {}
): ArtifactUpload {
  const queryClient = useQueryClient();
  const fileInputRef = useRef<HTMLInputElement>(null);
  const [pendingFile, setPendingFile] = useState<File | null>(null);
  const [summary, setSummary] = useState("");
  const [isDragging, setIsDragging] = useState(false);
  const chosenBase = useRef<Promise<UploadBase> | undefined>(undefined);
  const pressGuard = useSubmitGuard();
  const upload = useKeyedWrite<UploadResult, UploadPress, WritePress>({
    method: "POST",
    write: ({ base, file, name, summary }, bounds) =>
      uploadFile(owner, file, { base, name, summary }, bounds),
    file: ({ file }) => file,
    inline: true,
    label: ({ file }) => `Upload of ${file.name || "a file"}`,
    onSettled: () => pressGuard.release(),
    onMutate: pressOfWrite,
    onSuccess: async (result, _input, press) => {
      void refreshOwnerArtifacts(queryClient, owner);
      if (onReplaced !== undefined) {
        await onReplaced(press);
      } else if (result !== null) {
        void queryClient.invalidateQueries({ queryKey: ["artifact", result.artifact.id] });
      }
      setPendingFile(null);
      setSummary("");
    },
  });
  const held =
    pendingFile === null
      ? undefined
      : upload.stopped((variables) => variables.file === pendingFile);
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

export function ArtifactUploadRow({ upload }: { readonly upload: ArtifactUpload }): ReactNode {
  const ownRefusalId = useId();
  if (upload.pendingFile !== null) return <ArtifactUploadStaging upload={upload} />;
  return (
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

export function ArtifactUploadStaging({
  handBack,
  upload,
}: {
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
