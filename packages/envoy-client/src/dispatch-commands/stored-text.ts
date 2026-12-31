import { resolve as resolvePath } from "node:path";
import {
  MARKDOWN_DOCUMENT_MAX_BYTES,
  MARKDOWN_DOCUMENT_TOO_LARGE,
  uploadExtensionOf,
  utf8Bytes,
} from "@legion/contracts";
import { goBlankPattern } from "@legion/contracts/go-blank";
import type { BunFile } from "bun";
import { fileTextBytes, unstorableBytes } from "../dispatch-file-text";
import {
  DispatchAnswerMissingError,
  DispatchAnswerNotKeptError,
  type DispatchClient,
  DispatchServiceError,
} from "../dispatch-http";
import { messageFor } from "../errors";
import { ToolInputError } from "../tool-input-errors";
import { dispatchAnswered } from "./failures";
import { storedUpload } from "./stored-spelling";
import { uploadIsDocument } from "./upload-checks";

const MARKDOWN_ROUND_TRIP = "POST /api/v2/markdown-round-trips";
const FILE_ROUND_TRIP = "POST /api/v2/markdown-file-round-trips";

export function storedTextCheckFailed(failed: Extract<StoredTextCheck, { kind: "failed" }>): Error {
  const { error } = failed;
  const refused = dispatchAnswered(error, 401) || dispatchAnswered(error, 403);
  const again =
    error instanceof DispatchAnswerNotKeptError
      ? "Send the upload again, which asks it under a new key."
      : refused && error.code === "BROKER_TOKEN_PROOF_INVALID"
        ? "Send the upload again, which signs a new proof for the credential."
        : refused
          ? "Dispatch refused this session's credential, so each upload is refused until that credential changes."
          : "Send the upload again once that call is answered.";
  return new Error(
    `Dispatch could not say how it would store this text, so nothing was uploaded: ${failed.failure}. ${again}`,
    { cause: error }
  );
}

function roundTripRouteAbsent(error: unknown): error is DispatchServiceError {
  return dispatchAnswered(error, 404) || dispatchAnswered(error, 405);
}

export type StoredTextCheck =
  | { readonly kind: "kept" }
  | { readonly kind: "reordered"; readonly sent: string; readonly lines: readonly string[] }
  | { readonly kind: "refused"; readonly refusal: Error }
  | { readonly kind: "unchecked"; readonly failure: string; readonly routeAbsent: boolean }
  | { readonly kind: "failed"; readonly failure: string; readonly error: unknown };

function documentTooLarge(measured: string | Uint8Array | number): Error | undefined {
  const bytes =
    typeof measured === "number"
      ? measured
      : typeof measured === "string"
        ? utf8Bytes(measured)
        : measured.byteLength;
  return bytes > MARKDOWN_DOCUMENT_MAX_BYTES
    ? new Error(`CAP_EXCEEDED: ${MARKDOWN_DOCUMENT_TOO_LARGE}`)
    : undefined;
}

export function documentBytesRefusal(field: string, bytes: Uint8Array): Error | undefined {
  return documentTooLarge(bytes) ?? unstorableBytes(field, bytes);
}

export function documentFieldRefusal(field: string, text: string): Error | undefined {
  return Buffer.byteLength(text, "utf8") > MARKDOWN_DOCUMENT_MAX_BYTES || text.includes("\u0000")
    ? documentBytesRefusal(field, fileTextBytes(text))
    : undefined;
}

export function uploadedFile(cwd: string, path: string, name: string | undefined): BunFile {
  const local = resolvePath(cwd, path);
  if (uploadIsDocument({ name, path }, cwd)) return Bun.file(local, { type: "text/markdown" });
  const extension = name === undefined ? undefined : uploadExtensionOf(name);
  return Bun.file(local, {
    type: notMarkdown(Bun.file(extension === undefined ? local : `x.${extension}`).type),
  });
}

function notMarkdown(type: string): string {
  return type.split(";", 1)[0]?.trim().toLowerCase() === "text/markdown"
    ? "application/octet-stream"
    : type;
}

export type DocumentFileRead =
  | { readonly kind: "passed"; readonly bytes: Uint8Array<ArrayBuffer> | undefined }
  | { readonly kind: "refused"; readonly refusal: Error }
  | { readonly kind: "unread"; readonly error: unknown };

export async function documentFileRead(
  file: BunFile,
  held?: Uint8Array<ArrayBuffer>
): Promise<DocumentFileRead> {
  if (file.type.split(";", 1)[0]?.trim().toLowerCase() !== "text/markdown") {
    return { kind: "passed", bytes: undefined };
  }
  let bytes = held;
  if (bytes === undefined) {
    const stats = await file.stat().catch(() => undefined);
    if (stats !== undefined && !stats.isFile() && !stats.isDirectory()) {
      return { kind: "passed", bytes: undefined };
    }
    const tooLarge = stats === undefined ? undefined : documentTooLarge(stats.size);
    if (tooLarge !== undefined) return { kind: "refused", refusal: tooLarge };
    try {
      bytes = await file.bytes();
    } catch (error) {
      return { kind: "unread", error };
    }
  }
  const refusal = documentBytesRefusal("file", bytes);
  return refusal === undefined ? { kind: "passed", bytes } : { kind: "refused", refusal };
}

export async function documentFileBytes(
  file: BunFile,
  held?: Uint8Array<ArrayBuffer>
): Promise<Uint8Array<ArrayBuffer> | undefined> {
  const read = await documentFileRead(file, held);
  if (read.kind === "refused") throw read.refusal;
  if (read.kind === "unread") throw read.error;
  return read.bytes;
}

type RoundTripAnswer =
  | { readonly kind: "stored"; readonly stored: string }
  | { readonly kind: "refused"; readonly refusal: Error }
  | {
      readonly kind: "unanswered";
      readonly failure: string;
      readonly error: unknown;
      readonly routeAbsent: boolean;
    };

function unchecked(answer: Extract<RoundTripAnswer, { kind: "unanswered" }>): StoredTextCheck {
  return { kind: "unchecked", failure: answer.failure, routeAbsent: answer.routeAbsent };
}

async function askRoundTrip(
  client: () => DispatchClient,
  route: string,
  ask: (dispatch: DispatchClient) => Promise<string>
): Promise<RoundTripAnswer> {
  const dispatch = client();
  try {
    return { kind: "stored", stored: await ask(dispatch) };
  } catch (error) {
    const routeAbsent = roundTripRouteAbsent(error);
    if (!routeAbsent && error instanceof DispatchServiceError && error.textRefusal) {
      return { kind: "refused", refusal: error };
    }
    return {
      kind: "unanswered",
      failure:
        error instanceof DispatchAnswerNotKeptError
          ? `${route} wrote nothing, and Dispatch kept no copy of its answer (${error.code})`
          : error instanceof DispatchAnswerMissingError
            ? `${route} answered without the text it would store (${error.code})`
            : `${route} failed with ${messageFor(error).replace(/\.$/, "")}`,
      error,
      routeAbsent,
    };
  }
}

async function storedTextCheck(
  client: () => DispatchClient,
  tool: string,
  name: string,
  content: string,
  force: boolean
): Promise<StoredTextCheck> {
  const tooLarge = documentTooLarge(content);
  if (tooLarge !== undefined) return { kind: "refused", refusal: tooLarge };
  if (content === "") return { kind: "kept" };
  const answer = await askRoundTrip(client, MARKDOWN_ROUND_TRIP, (dispatch) =>
    dispatch.markdownRoundTrip(content, !force)
  );
  const blank = goBlankPattern.test(content);
  switch (answer.kind) {
    case "refused":
      return answer;
    case "unanswered":
      return blank || answer.routeAbsent
        ? unchecked(answer)
        : { kind: "failed", failure: answer.failure, error: answer.error };
    case "stored": {
      if (blank) return { kind: "kept" };
      const upload = storedUpload(content, answer.stored, name);
      if ("refusal" in upload) {
        return { kind: "refused", refusal: new ToolInputError(tool, [upload.refusal]) };
      }
      return upload.reordered.length === 0
        ? { kind: "kept" }
        : { kind: "reordered", sent: upload.sent, lines: upload.reordered };
    }
  }
}

async function storedFileCheck(
  client: () => DispatchClient,
  bytes: Uint8Array,
  force: boolean
): Promise<StoredTextCheck> {
  const answer = await askRoundTrip(client, FILE_ROUND_TRIP, (dispatch) =>
    dispatch.fileRoundTrip(bytes, !force)
  );
  switch (answer.kind) {
    case "stored":
      return { kind: "kept" };
    case "refused":
      return answer;
    case "unanswered":
      return unchecked(answer);
  }
}

export function artifactTextCheck(upload: {
  readonly tool: string;
  readonly name: string;
  readonly content: string | undefined;
  readonly bytes: Uint8Array | undefined;
  readonly force: boolean;
  readonly textClient: () => DispatchClient;
  readonly fileClient: () => DispatchClient;
}): (() => Promise<StoredTextCheck>) | undefined {
  const { tool, name, content, bytes, force } = upload;
  if (content !== undefined) {
    return () => storedTextCheck(upload.textClient, tool, name, content, force);
  }
  if (bytes !== undefined) return () => storedFileCheck(upload.fileClient, bytes, force);
  return undefined;
}
