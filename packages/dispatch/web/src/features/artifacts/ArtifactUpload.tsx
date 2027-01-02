import type { Artifact, Version } from "@legion/contracts";
import { DISPATCH_FILE_PICKER_UPLOAD_SOURCE } from "@legion/contracts/dispatch-api-limits";
import { isPictureType, pictureCaption } from "@legion/contracts/dispatch-text-rules";
import { Button, Field, Input } from "@legion/design/ui";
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
import {
  ARM_ON_PRESS,
  armAcceptedPress,
  focusLost,
  holdHandOff,
  pressOfWrite,
  pressWriteOut,
  useFocusPlace,
  type WritePress,
} from "../../components/focus-place";
import { heldField, heldPress, keepFocusOnPress } from "../../components/held-press";
import { OutlineRefusal } from "../../components/OutlineRefusal";
import { QueryError } from "../../components/QueryError";
import { PagePalette } from "../../components/tooltips";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { calloutInfoBg, calloutInfoBorder } from "../../theme/classes";
import {
  dangerText,
  pageMutedText,
  pressClearance,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import {
  endedWithoutVerdict,
  NothingSentError,
  retriesUnderItsKey,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { useCardReadHold } from "../writes/read-hold";
import { useDrawn, useKeyedWrite } from "../writes/useKeyedWrite";
import { STOPPED_UPLOAD_WORDS, SUMMARY_HELD_TEXT, UPLOAD_FAILED_TEXT } from "./upload-words";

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

export type UploadBase =
  | { readonly token: string | undefined; readonly deleteCount: number | undefined }
  | { readonly unreadable: unknown };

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

export const UPLOAD_BASE_UNREADABLE_REFUSAL =
  "Could not read the document this upload would replace, so nothing was uploaded.";

export class UploadBaseUnreadableError extends NothingSentError {
  constructor(cause: unknown) {
    const said = cause instanceof ApiError ? ` ${cause.message}` : "";
    super(`${UPLOAD_BASE_UNREADABLE_REFUSAL}${said}`, { cause });
    this.name = "UploadBaseUnreadableError";
  }
}

type ReadUploadBase = () => Promise<UploadBase>;

function uploadBaseReader(
  owner: ArtifactOwner,
  file: File,
  captured: UploadBase,
  name?: string
): ReadUploadBase {
  let base = captured;
  let tried = false;
  return async () => {
    if (tried && "unreadable" in base) base = await captureUploadBase(owner, file, name);
    tried = true;
    return base;
  };
}

export async function uploadFile(
  owner: ArtifactOwner,
  file: File,
  options: {
    readBase: ReadUploadBase;
    name?: string;
    summary?: string;
    uploadSource?: UploadSource;
  },
  bounds: WriteBounds
): Promise<UploadResult> {
  const base = await options.readBase();
  if ("unreadable" in base) throw new UploadBaseUnreadableError(base.unreadable);
  const { deleteCount, token } = base;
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

const UPLOAD_AGAIN_REFUSAL = "Upload the file again.";
const ANOTHER_UPLOAD_NOTE =
  "Uploading the file again is a new upload, which Dispatch may store a second time.";

const NO_REASON_TEXT = "Dispatch gave no reason.";

export function namesTheVersionThatStands(error: ApiError): boolean {
  const current = error.body.current;
  return typeof current === "object" && current !== null && "document" in current;
}

function uploadErrorMessage(error: unknown, uploadAgain: string): string {
  if (error instanceof UploadBaseUnreadableError) return error.message;
  if (error instanceof ApiError) {
    const reason = error.message.trim();
    if (error.code === "PRECONDITION_FAILED") {
      return namesTheVersionThatStands(error)
        ? UPLOAD_BASE_REFUSAL
        : `${uploadAgain} ${reason || NO_REASON_TEXT}`;
    }
    if (error.code === "PRECONDITION_REQUIRED") {
      return UPLOAD_BASE_REQUIRED_REFUSAL;
    }
    return reason || UPLOAD_FAILED_TEXT;
  }
  return UPLOAD_FAILED_TEXT;
}

const UPLOAD_METHOD = "POST";

export function uploadFailureNote(
  error: Error | null,
  words: {
    readonly again?: string;
    readonly anew?: string;
    readonly name?: string;
  } = {}
): string {
  const { again, anew, name } = words;
  if (error === null || !endedWithoutVerdict(error)) {
    const reason = uploadErrorMessage(
      error,
      again === undefined ? UPLOAD_AGAIN_REFUSAL : `Press ${again} again.`
    );
    return name ? `${name}: ${reason}` : reason;
  }
  const { made, what } = STOPPED_UPLOAD_WORDS;
  return stoppedWriteNote(
    name ? `${what} of ${name}` : what,
    made,
    anew !== undefined
      ? { anew, stopped: error }
      : { ...(again === undefined ? {} : { again }), method: UPLOAD_METHOD, stopped: error }
  );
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

function artifactListKey(owner: ArtifactOwner): readonly string[] {
  if ("issue" in owner) return ["artifacts", owner.issue];
  if ("project" in owner) return ["project", owner.project, "artifacts"];
  return ["agent-artifacts", owner.session];
}

export function refreshOwnerArtifacts(
  queryClient: QueryClient,
  owner: ArtifactOwner
): Promise<void> {
  const list = queryClient.invalidateQueries({ queryKey: artifactListKey(owner) });
  if (!("issue" in owner)) return list;
  return Promise.all([
    list,
    queryClient.invalidateQueries({ queryKey: ["issue", owner.issue] }),
    queryClient.invalidateQueries({ queryKey: ["issue-summary", owner.issue] }),
  ]).then(() => undefined);
}

function readListAfterDoubt(queryClient: QueryClient, owner: ArtifactOwner, error: Error): void {
  if (!endedWithoutVerdict(error)) return;
  void queryClient.invalidateQueries({ exact: true, queryKey: artifactListKey(owner) });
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
  error: Error | null;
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
  const readHeld = useCardReadHold();
  const retried = useRef<File | null>(null);
  const [retrying, setRetrying] = useState(false);
  const drawn = useDrawn(true);
  const upload = useKeyedWrite<
    UploadResult,
    {
      readBase: ReadUploadBase;
      draft: Draft;
      file: File;
      owner: ArtifactOwner;
      uploadSource?: UploadSource;
    }
  >({
    method: UPLOAD_METHOD,
    write: ({ file, owner, readBase, uploadSource }, bounds) =>
      uploadFile(owner, file, { readBase, uploadSource }, bounds),
    file: ({ file }) => file,
    inline: () => drawn.current === true,
    label: ({ file }) => `Upload of ${file.name || "a file"}`,
    onSuccess: (_landed, { owner }) => {
      void refreshOwnerArtifacts(queryClient, owner);
    },
    onError: (error, { owner }) => readListAfterDoubt(queryClient, owner, error),
    onSettled: (landed, _error, { draft, file, owner }) => {
      settle(landed ? uploadedFileText(owner, file, landed) : undefined, draft);
      if (retried.current !== file) return;
      retried.current = null;
      setRetrying(false);
    },
  });
  const send = async (
    files: readonly File[],
    owner: ArtifactOwner,
    draft: Draft,
    uploadSource?: UploadSource,
    ending?: Error | null
  ): Promise<void> => {
    add(files.length, draft);
    const out = pressWriteOut(pressOfWrite());
    for (const file of files) {
      const readBase = uploadBaseReader(owner, file, await captureUploadBase(owner, file));
      upload.anew({ draft, file, owner, readBase, uploadSource }, ending);
    }
    out();
  };
  const take = (
    files: readonly File[],
    owner: ArtifactOwner,
    draft: Draft,
    uploadSource?: UploadSource
  ) => {
    if (readHeld()) return;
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
    isPending: upload.isPending || retrying,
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
      if (last === undefined || retried.current !== null) {
        return;
      }
      retried.current = last.file;
      setRetrying(true);
      const stopped = retriesUnderItsKey(upload.error ?? undefined)
        ? upload.stopped((variables) => variables === last)
        : undefined;
      if (stopped === undefined) {
        void send([last.file], last.owner, last.draft, last.uploadSource, upload.error);
        return;
      }
      add(1, last.draft);
      upload.again(stopped);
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
  onPage = false,
  showRefusal = true,
  upload,
}: {
  into?: string;
  offerRetry?: boolean;
  onPage?: boolean;
  showRefusal?: boolean;
  upload: DraftUpload<Draft>;
}): ReactNode {
  const refusal = {
    message: uploadFailureNote(upload.error),
    onRetry: offerRetry ? upload.retry : undefined,
    retrying: upload.isPending,
  };
  return (
    <>
      {upload.pending > 0 ? (
        <p className={`text-sm ${onPage ? pageMutedText : textMutedOnSurfaceMuted}`} role="status">
          Uploading file…
        </p>
      ) : null}
      {showRefusal && upload.isError ? (
        <div className="wrap-anywhere">
          {onPage ? (
            <OutlineRefusal {...refusal} onMouseDown={keepFocusOnPress} />
          ) : (
            <QueryError {...refusal} />
          )}
        </div>
      ) : null}
      {upload.madeUnanswered === null ? null : (
        <LandedWithoutAnswer
          tone={onPage ? pageMutedText : undefined}
          what={`The upload of ${upload.madeUnanswered}`}
        >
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
  error: Error | null;
  fileInputRef: RefObject<HTMLInputElement | null>;
  isPending: boolean;
  madeUnanswered: string | null;
  openPicker(): void;
  pendingFile: File | null;
  refusal: string | null;
  refusedFile: File | undefined;
  selectFile(event: ChangeEvent<HTMLInputElement>): void;
  sending: boolean;
  setSummary(value: string): void;
  summary: string;
  summaryHeld: boolean;
}

interface UploadPress {
  readBase: ReadUploadBase;
  file: File;
  name: string | undefined;
  summary: string | undefined;
}

interface StagedUpload {
  readonly base: Promise<UploadBase> | undefined;
  readonly file: File | null;
  readonly passedError: Error | null;
  readonly summary: string;
}

const NOTHING_STAGED: StagedUpload = {
  base: undefined,
  file: null,
  passedError: null,
  summary: "",
};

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
  const [staged, setStaged] = useState(NOTHING_STAGED);
  const { file: pendingFile, summary } = staged;
  const setSummary = (value: string) => setStaged((current) => ({ ...current, summary: value }));
  const [pressed, setPressed] = useState<File | null>(null);
  const [isDragging, setIsDragging] = useState(false);
  const pressGuard = useSubmitGuard();
  const drawn = useDrawn(true);
  const upload = useKeyedWrite<UploadResult, UploadPress, WritePress>({
    method: UPLOAD_METHOD,
    write: ({ file, name, readBase, summary }, bounds) =>
      uploadFile(owner, file, { name, readBase, summary }, bounds),
    file: ({ file }) => file,
    inline: () => drawn.current === true,
    label: ({ file }) => `Upload of ${file.name || "a file"}`,
    onSettled: (_landed, _error, { file }) => {
      setPressed((current) => (current === file ? null : current));
      pressGuard.release();
    },
    onError: (error) => readListAfterDoubt(queryClient, owner, error),
    onMutate: pressOfWrite,
    onSuccess: async (result, { file }, press) => {
      void refreshOwnerArtifacts(queryClient, owner);
      if (onReplaced !== undefined) {
        await onReplaced(press);
      } else if (result !== null) {
        void queryClient.invalidateQueries({ queryKey: ["artifact", result.artifact.id] });
      }
      setStaged((current) =>
        current.file === null || current.file === file ? NOTHING_STAGED : current
      );
    },
  });
  const passed =
    pendingFile !== null &&
    pendingFile !== upload.variables?.file &&
    upload.error === staged.passedError;
  const held =
    pendingFile === null
      ? undefined
      : upload.stopped((variables) => variables.file === pendingFile);
  const send = async (file: File, base: UploadBase | Promise<UploadBase>): Promise<void> => {
    const said = summary.trim();
    const ending = upload.variables?.file === file ? upload.error : undefined;
    const release = holdHandOff();
    try {
      const readBase = uploadBaseReader(owner, file, await base, name);
      upload.anew({ file, name, readBase, summary: said === "" ? undefined : said }, ending);
    } finally {
      release();
    }
  };
  const receive = (file: File | undefined) => {
    if (file === undefined || refusal !== null) {
      return;
    }
    upload.forgetUnanswered();
    const base = captureUploadBase(owner, file, name);
    if (immediate) {
      const chooser = document.activeElement;
      if (chooser !== null && !focusLost()) armAcceptedPress(chooser);
      setPressed(file);
      void send(file, base);
    } else {
      setStaged((current) => ({
        base,
        file,
        passedError: upload.error,
        summary: pressed !== null && pressed === current.file ? "" : current.summary,
      }));
    }
  };

  return {
    cancel: () => {
      setStaged(NOTHING_STAGED);
      if (upload.isError && !endedWithoutVerdict(upload.error)) upload.reset();
    },
    confirm: () => {
      const file = pendingFile;
      if (file === null) {
        return;
      }
      pressGuard.guard(() => {
        const stopped = upload.stopped((variables) => variables.file === file);
        setPressed(file);
        setStaged((current) => ({
          ...current,
          base: undefined,
          summary: stopped === undefined ? current.summary : (stopped.variables.summary ?? ""),
        }));
        if (stopped !== undefined) {
          upload.again(stopped);
          return;
        }
        void send(file, staged.base ?? captureUploadBase(owner, file, name));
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
    error: passed ? null : upload.error,
    fileInputRef,
    isPending: upload.isPending || pressed !== null,
    madeUnanswered:
      upload.unanswered === undefined
        ? null
        : (upload.unanswered.variables.name ??
          (upload.unanswered.variables.file.name || "the file")),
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
    sending: pressed !== null && pressed === pendingFile,
    setSummary,
    summary: held === undefined ? summary : (held.variables.summary ?? ""),
    summaryHeld: held !== undefined,
  };
}

export function ArtifactUploadRow({ upload }: { readonly upload: ArtifactUpload }): ReactNode {
  const ownRefusalId = useId();
  return (
    <PagePalette>
      {upload.pendingFile !== null ? (
        <ArtifactUploadStaging upload={upload} />
      ) : (
        <div className="flex min-w-0 shrink-0 flex-wrap items-center gap-2">
          <Button
            data-acts-at-once=""
            onClick={heldPress(false, upload.openPicker).onClick}
            refused={
              upload.refusal === null ? undefined : { id: ownRefusalId, words: upload.refusal }
            }
            variant="secondary-compact"
          >
            Upload
          </Button>
          {upload.refusal === null ? null : (
            <span className={`text-xs ${textMutedOnSurface}`} id={ownRefusalId}>
              {upload.refusal}
            </span>
          )}
          <ArtifactUploadStatus upload={upload} />
        </div>
      )}
    </PagePalette>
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
  const summaryHeldId = useId();
  const noteFocus = useFocusPlace(
    () => line.current,
    () => handBack?.() ?? null
  );
  const status = <ArtifactUploadStatus upload={upload} />;
  if (upload.pendingFile === null) return status;
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of the line took the focus, for the hand-off when a commit takes the line away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside the line (`armOnPress`), so the line needs no role of its own.
    <div
      className={`flex w-full min-w-0 flex-wrap items-center gap-2 ${pressClearance}`}
      {...ARM_ON_PRESS}
      onFocus={noteFocus}
      ref={line}
    >
      <span className={`min-w-0 truncate text-sm ${textMutedOnSurface}`}>
        {upload.pendingFile.name}
      </span>
      <div className="min-w-40 flex-1 touch-floor:min-w-11">
        <Field
          describedBy={upload.summaryHeld ? summaryHeldId : undefined}
          label="Summary (optional)"
          labelHidden
        >
          <Input
            {...heldField(upload.summaryHeld)}
            onChange={(event) => upload.setSummary(event.target.value)}
            placeholder="Summary (optional)"
            tabIndex={upload.summaryHeld ? -1 : undefined}
            value={upload.summary}
          />
        </Field>
      </div>
      <Button
        onClick={heldPress(upload.isPending, upload.confirm).onClick}
        pending={upload.isPending}
        variant="secondary-compact"
      >
        {upload.sending ? "Uploading…" : "Upload"}
      </Button>
      <Button
        onClick={heldPress(upload.isPending, upload.cancel).onClick}
        pending={upload.isPending}
        variant="link"
      >
        Cancel
      </Button>
      {upload.summaryHeld ? (
        <p className={`w-full text-xs ${textMutedOnSurface}`} id={summaryHeldId}>
          {SUMMARY_HELD_TEXT}
        </p>
      ) : null}
      {status}
    </div>
  );
}

export function ArtifactUploadStatus({ upload }: { upload: ArtifactUpload }): ReactNode {
  const staged = upload.pendingFile !== null && upload.pendingFile === upload.refusedFile;
  if (upload.isPending) {
    return (
      <p className={`w-full text-sm ${textMutedOnSurface}`} role="status">
        Uploading artifact…
      </p>
    );
  }
  if (upload.error !== null) {
    return (
      <p className={`w-full wrap-anywhere text-sm ${dangerText}`} role="alert">
        {uploadFailureNote(
          upload.error,
          staged
            ? { again: "Upload" }
            : { anew: ANOTHER_UPLOAD_NOTE, name: upload.refusedFile?.name }
        )}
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
