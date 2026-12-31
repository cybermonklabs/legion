import { basename, resolve as resolvePath } from "node:path";
import type {
  Actor,
  Artifact,
  ArtifactUploadResponse,
  AskRead,
  CreateArtifactInput,
  CreateAskInput,
  DispatchEvent,
} from "@legion/contracts";
import { SESSION_ID_PATTERN } from "@legion/contracts";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { mayHaveReachedServer } from "@legion/contracts/http-status";
import { bodyWasCut, carriedItem, type WholeBody, wholeCarriedBody } from "./delivery";
import { leftOutWords } from "./dispatch-commands/as-of";
import { ISSUE_ROLE_DOCUMENT_SLUGS } from "./dispatch-commands/upload-checks";
import {
  type AsOfRead,
  type DispatchClient,
  DispatchGatewayError,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "./dispatch-http";
import { type Owner, parseDispatchRef } from "./dispatch-owner";
import {
  type AgentArtifactRef,
  type DatedText,
  isPictureType,
  type LocalPicture,
  oversizePictureText,
  PICTURE_SHOWN_MAX_BYTES,
  PICTURE_UPLOAD_MAX_BYTES,
  PICTURES_SHOWN_MAX,
  PICTURES_SHOWN_MAX_BYTES,
  pictureLine,
  readPictureHead,
  sniffPictureType,
  type ToolImage,
  toolImage,
  withPictureLines,
} from "./dispatch-pictures";
import { messageFor } from "./errors";

const PICTURE_TYPE_NAMES = "a PNG, JPEG, GIF or WebP";

export async function localPictures(
  images: unknown,
  cwd: string,
  problems: string[]
): Promise<LocalPicture[]> {
  if (!Array.isArray(images)) return [];
  const checked = await Promise.all(images.map((path: unknown) => localPicture(path, cwd)));
  const pictures: LocalPicture[] = [];
  for (const outcome of checked) {
    if (typeof outcome === "string") problems.push(outcome);
    else if (outcome !== undefined) pictures.push(outcome);
  }
  return pictures;
}

async function localPicture(
  path: unknown,
  cwd: string
): Promise<LocalPicture | string | undefined> {
  if (typeof path !== "string" || path === "") return undefined;
  const absolute = resolvePath(cwd, path);
  const file = Bun.file(absolute);
  let size: number;
  let head: Uint8Array;
  try {
    const stats = await file.stat();
    if (!stats.isFile()) return `images: ${path} is not a file`;
    size = stats.size;
    head = await readPictureHead(absolute);
  } catch (error) {
    return `images: ${path} cannot be read: ${messageFor(error)}`;
  }
  if (size > PICTURE_UPLOAD_MAX_BYTES) {
    return `images: ${path} is ${size.toLocaleString("en-US")} bytes, over the ${PICTURE_UPLOAD_MAX_BYTES / 1024 / 1024} MiB one Dispatch upload takes`;
  }
  const type = sniffPictureType(head);
  if (type === undefined) {
    return `images: ${path} is not ${PICTURE_TYPE_NAMES} picture (judged by its bytes, not its name)`;
  }
  const name = basename(absolute);
  // The upload's name is the file's; Dispatch trims it with Go's strings.TrimSpace and refuses an
  // upload left with no name (core/artifacts.go uploadKind), after any earlier picture is stored.
  if (goTrimSpace(name) === "") {
    return `images: ${path} has a file name of only spaces, and Dispatch refuses an upload with no name: rename the file`;
  }
  return { path, name, file: Bun.file(absolute, { type }), size, head };
}

export type UploadedPicture = NonNullable<CreateAskInput["pictures"]>[number];

// The slug that Dispatch's decisions document had, which an issue's uploads may no longer take
// (refs.RetiredDecisionsSlug, core.DecisionsAreNodes).
const RETIRED_DECISIONS_SLUG = "decisions-md";

export interface ProjectedPictures {
  readonly pictures: UploadedPicture[];
  // Why the server would refuse an upload, each after it had stored the uploads before it.
  readonly problems: string[];
}

// An older Dispatch server, one that lists no ask preflight, stores an ask's question as the CLI
// writes it and counts all of it toward its question limit, so the CLI must judge the question's
// picture lines before it uploads anything. This projects the address each upload would get from
// the owner's artifact list. It is only that gate: the list can omit artifacts whose slugs the
// server still holds, such as retired ones, and the server assigns the real address. The CLI
// writes the address each upload answer names, never this projection.
// From the same list it finds the uploads that such a server refuses where it places them
// (core/artifacts.go uploadDestinationOf): on an issue, a new name whose slug is the retired
// decisions document's or one of the issue's role documents', and under an existing name, a
// deleted artifact, a role document, or an artifact of another kind than a picture.
export async function projectPictureAddresses(
  client: DispatchClient,
  owner: Owner,
  pictures: readonly Pick<LocalPicture, "name" | "path">[]
): Promise<ProjectedPictures> {
  if (pictures.length === 0) return { pictures: [], problems: [] };
  const scope = owner.kind === "issue" ? owner.issue : owner.project;
  const includeDeleted = { includeDeleted: true };
  const artifacts =
    owner.kind === "issue"
      ? await client.listIssueArtifacts(scope, {}, includeDeleted)
      : await client.listProjectArtifacts(scope, true, {}, includeDeleted);
  const slots = new Map(
    artifacts.map(({ name, slug, kind, role, deleted_at, deleted_by, versions }) => [
      slug,
      {
        name,
        slug,
        kind,
        role: role ?? "",
        deleted: deleted_at != null && deleted_by != null,
        version: versions?.at(-1)?.number ?? 0,
      },
    ])
  );
  const problems: string[] = [];
  const projected = pictures.map(({ name, path }) => {
    const uploadName = goTrimSpace(name);
    let slot =
      slots.get(uploadName) ?? [...slots.values()].find((item) => item.name === uploadName);
    if (slot === undefined) {
      const slugPart = uploadName
        .replace(/\u0130/g, "I")
        .toLowerCase()
        .replace(/[^a-z0-9]+/g, "-");
      const base = slugPart.replace(/^-|-$/g, "") || "artifact";
      let slug = base;
      for (let suffix = 2; slots.has(slug); suffix++) slug = `${base}-${suffix}`;
      if (owner.kind === "issue" && base === RETIRED_DECISIONS_SLUG) {
        problems.push(
          `images: ${path} would be named ${uploadName}, whose slug is ${base}, a decisions document's, and Dispatch refuses that name on an issue: rename the file`
        );
      } else if (owner.kind === "issue" && ISSUE_ROLE_DOCUMENT_SLUGS.has(slug)) {
        problems.push(
          `images: ${path} would be named ${uploadName}, whose slug ${slug} is that of a document the issue holds beside its spec, and Dispatch refuses a picture under it: rename the file`
        );
      }
      slot = { name: uploadName, slug, kind: "image", role: "", deleted: false, version: 0 };
      slots.set(slug, slot);
    } else if (slot.deleted) {
      problems.push(
        `images: ${path} would be named ${uploadName}, which names the deleted artifact ${slot.slug} of ${scope}, and Dispatch refuses an upload over it: rename the file`
      );
    } else if (
      owner.kind === "issue" &&
      (slot.role !== "" || ISSUE_ROLE_DOCUMENT_SLUGS.has(slot.slug))
    ) {
      problems.push(
        `images: ${path} would be named ${uploadName}, which names ${slot.slug}, a document the issue holds beside its spec, and Dispatch refuses a picture under it: rename the file`
      );
    } else if (slot.kind !== "image") {
      problems.push(
        `images: ${path} would be named ${uploadName}, which names ${slot.slug}, an artifact of kind ${slot.kind}, and Dispatch refuses a picture as its next version: rename the file`
      );
    }
    slot.version++;
    return { name, ref: `dispatch://${scope}/artifact/${slot.slug}@v${slot.version}` };
  });
  return { pictures: projected, problems };
}

export function withUploadedPictures(text: string, pictures: readonly UploadedPicture[]): string {
  return withPictureLines(
    text,
    pictures.map(({ name, ref }) => pictureLine(name, ref))
  );
}

export async function uploadPictures(
  pictures: readonly Pick<LocalPicture, "path" | "name" | "file">[],
  owner: string,
  upload: (input: CreateArtifactInput) => Promise<ArtifactUploadResponse>,
  actor: Actor
): Promise<UploadedPicture[]> {
  const uploads: UploadedPicture[] = [];
  for (const picture of pictures) {
    let uploaded: ArtifactUploadResponse;
    try {
      uploaded = await upload({ name: picture.name, file: picture.file, actor });
    } catch (error) {
      const earlier =
        uploads.length === 0
          ? ""
          : `; the pictures before it are uploaded (${uploads.map(({ ref }) => ref).join(", ")})`;
      const landed =
        error instanceof DispatchWriteLandedError ||
        (error instanceof Error && error.cause instanceof DispatchWriteLandedError);
      const refused =
        error instanceof DispatchGatewayError
          ? !error.mayHaveReachedDispatch
          : error instanceof DispatchServiceError && !mayHaveReachedServer(error.status);
      if (landed || refused) {
        throw new Error(
          `images: ${picture.path} ${landed ? "was uploaded" : "was not uploaded"}: ` +
            `${messageFor(error).replace(/\.$/, "")}. Nothing was posted${earlier}.`
        );
      }
      const got =
        error instanceof DispatchWriteUnsettledError
          ? error.answer
          : error instanceof DispatchGatewayError
            ? `${error.code}: ${error.answer}`
            : messageFor(error).replace(/\.$/, "");
      throw new Error(
        `images: ${picture.path} may or may not have been uploaded: ${got}. Nothing was ` +
          `posted${earlier}: check whether the picture was uploaded before you run the call ` +
          "again, which uploads it again."
      );
    }
    uploads.push({
      name: picture.name,
      ref: `dispatch://${owner}/artifact/${uploaded.artifact.slug}@v${uploaded.version.number}`,
    });
  }
  return uploads;
}

const AGENT_ARTIFACT_REF = new RegExp(
  `^dispatch://agent/(${SESSION_ID_PATTERN})/artifact/([^/@]+)(?:@v(\\d+))?$`,
  "u"
);

export function parseAgentArtifactRef(ref: string): AgentArtifactRef | null {
  const match = ref.match(AGENT_ARTIFACT_REF);
  if (match === null) return null;
  const [, session, slug, version] = match;
  if (
    session === undefined ||
    slug === undefined ||
    (version !== undefined && Number(version) < 1)
  ) {
    return null;
  }
  return { session, slug, ...(version === undefined ? {} : { version: Number(version) }) };
}

export function datedBodies(
  records: readonly {
    readonly body: string;
    readonly created_at: string;
    readonly edited_at?: string | null;
  }[]
): DatedText[] {
  return records.flatMap((record) => {
    const body: string | undefined = record.body;
    return body === undefined ? [] : [{ text: body, at: record.edited_at ?? record.created_at }];
  });
}

export function askTexts({ ask, replies }: AskRead): DatedText[] {
  const question: string | undefined = ask.question;
  return [
    ...(question === undefined ? [] : [{ text: question, at: ask.created_at }]),
    ...(ask.answer?.text ? [{ text: ask.answer.text, at: ask.answer.at }] : []),
    ...(ask.resolution === undefined
      ? []
      : [{ text: ask.resolution.reason, at: ask.resolution.at }]),
    ...datedBodies(replies ?? []),
  ];
}

export function eventTexts(event: DispatchEvent): DatedText[] {
  let texts: readonly (string | null | undefined)[];
  switch (event.type) {
    case "ask.opened":
    case "ask.anchor_refreshed":
    case "ask.edited":
    case "ask.handed_back":
    case "ask.answered":
    case "ask.resolved":
      texts = [
        event.payload.question,
        event.payload.answer?.text,
        event.payload.resolution?.reason,
      ];
      break;
    case "comment.created":
    case "comment.answered":
    case "comment.anchor_refreshed":
    case "comment.edited":
    case "comment.resolved":
    case "comment.reopened":
    case "suggestion.accepted":
    case "suggestion.rejected":
    case "message.created":
    case "message.answered":
    case "message.edited":
      texts = [event.payload.body];
      break;
    default:
      texts = [];
  }
  return texts
    .filter((text): text is string => typeof text === "string" && text !== "")
    .map((text) => ({ text, at: event.created_at }));
}

export async function eventTextsWhole(
  client: DispatchClient,
  events: readonly DispatchEvent[],
  read: AsOfRead = {}
): Promise<DatedText[]> {
  const reads = new Map<string, Promise<WholeBody | undefined>>();
  const whole = await Promise.all(
    events.map(async (event) => {
      const item = bodyWasCut(event.payload) ? carriedItem(event) : undefined;
      if (item === undefined) return eventTexts(event);
      const key = `${item.resource}:${item.id}`;
      let body = reads.get(key);
      if (body === undefined) {
        body = wholeCarriedBody(client, item, undefined, read);
        reads.set(key, body);
      }
      const stored = await body;
      return stored === undefined
        ? eventTexts(event)
        : [{ text: stored.body, at: event.created_at }];
    })
  );
  return whole.flat();
}

export interface PicturesRead {
  readonly lines: readonly string[];
  readonly images: readonly ToolImage[];
  readonly shown: readonly string[];
}

export function shownPictureLine(
  index: number,
  address: string,
  name: string,
  mimeType: string,
  bytes: number
): string {
  return `- image ${index}: ${address} (${name}, ${mimeType}, ${bytes.toLocaleString("en-US")} bytes)`;
}

const SHOWN_PICTURE_LINE = /^- image [1-9][0-9]*: (dispatch:\/\/[^\s()]+@v[1-9][0-9]*) \(/gm;

export function shownPictureAddresses(texts: Iterable<string>): string[] {
  const addresses = new Set<string>();
  for (const text of texts) {
    for (const match of text.matchAll(SHOWN_PICTURE_LINE)) addresses.add(match[1] as string);
  }
  return [...addresses];
}

interface PictureTarget {
  readonly key: string;
  readonly read: (client: DispatchClient, read: AsOfRead) => Promise<Artifact>;
  readonly version: number;
}

function pictureTarget(address: string): PictureTarget | undefined {
  const agent = parseAgentArtifactRef(address);
  if (agent !== null) {
    if (agent.version === undefined) return undefined;
    return {
      key: `agent/${agent.session}/${agent.slug}`,
      read: (client, read) => client.getAgentArtifact(agent.session, agent.slug, read),
      version: agent.version,
    };
  }
  const ref = parseDispatchRef(address);
  if (ref?.kind !== "artifact" || ref.version === undefined) return undefined;
  const { owner, id: slug } = ref;
  return owner.kind === "issue"
    ? {
        key: `${owner.issue}/${slug}`,
        read: (client, read) => client.getIssueArtifact(owner.issue, slug, read),
        version: ref.version,
      }
    : {
        key: `${owner.project}/${slug}`,
        read: (client, read) => client.getProjectArtifact(owner.project, slug, read),
        version: ref.version,
      };
}

const SESSIONS_SHOWN_MAX = 64;

const picturesShown = new Map<string, Set<string>>();

export function shownPictures(sessionId: string): Set<string> {
  const shown = picturesShown.get(sessionId) ?? new Set<string>();
  picturesShown.delete(sessionId);
  picturesShown.set(sessionId, shown);
  const oldest = picturesShown.keys().next();
  if (picturesShown.size > SESSIONS_SHOWN_MAX && oldest.done !== true) {
    picturesShown.delete(oldest.value);
  }
  return shown;
}

export function forgetShownPictures(sessionId: string): void {
  picturesShown.delete(sessionId);
}

export async function readPictures(
  client: DispatchClient,
  addresses: readonly string[],
  shown?: ReadonlySet<string>,
  read: AsOfRead = {}
): Promise<PicturesRead> {
  if (addresses.length === 0) return { lines: [], images: [], shown: [] };
  const artifacts = new Map<string, Promise<Artifact>>();
  const images: ToolImage[] = [];
  const showing: string[] = [];
  const lines = ["Pictures:"];
  let shownBytes = 0;
  const overBudget = `past this read's ${PICTURES_SHOWN_MAX_BYTES / 1024 / 1024} MiB of pictures; dispatch doc-read shows it`;
  for (const address of addresses) {
    const skip = (reason: string) => lines.push(`- not shown: ${address} (${reason})`);
    if (shown?.has(address)) {
      skip("shown earlier this session; dispatch doc-read shows it again");
      continue;
    }
    if (images.length === PICTURES_SHOWN_MAX) {
      skip(`past this read's ${PICTURES_SHOWN_MAX} pictures; dispatch doc-read shows it`);
      continue;
    }
    const target = pictureTarget(address);
    if (target === undefined) {
      skip("names no versioned Dispatch artifact");
      continue;
    }
    try {
      let artifactRead = artifacts.get(target.key);
      if (artifactRead === undefined) {
        artifactRead = target.read(client, read);
        artifacts.set(target.key, artifactRead);
      }
      const artifact = await artifactRead;
      const version = (artifact.versions ?? []).find(
        (candidate) => candidate.number === target.version
      );
      if (version === undefined) {
        skip(`${artifact.name} has no version ${target.version}`);
        continue;
      }
      const kind: Artifact["kind"] | undefined = artifact.kind;
      if (kind !== "image") {
        skip(
          kind === undefined
            ? `${artifact.name}'s kind is ${leftOutWords(read.asOf)}, so it is not shown as a picture`
            : `${artifact.name} is a ${kind}, not a picture`
        );
        continue;
      }
      const mime = version.mime?.split(";")[0]?.trim();
      if (mime !== undefined && !isPictureType(mime)) {
        skip(`${artifact.name} is ${mime}, not ${PICTURE_TYPE_NAMES} a model is shown`);
        continue;
      }
      if (version.size !== undefined && version.size > PICTURE_SHOWN_MAX_BYTES) {
        skip(oversizePictureText(artifact.name, version.size));
        continue;
      }
      if (version.size !== undefined && shownBytes + version.size > PICTURES_SHOWN_MAX_BYTES) {
        skip(overBudget);
        continue;
      }
      const file = await client.fileVersion(artifact.id, target.version, read);
      const image = toolImage(file.bytes);
      if (image === undefined) {
        skip(
          sniffPictureType(file.bytes) === undefined
            ? `${artifact.name} is not ${PICTURE_TYPE_NAMES} a model is shown`
            : oversizePictureText(artifact.name, file.bytes.length)
        );
        continue;
      }
      if (shownBytes + file.bytes.length > PICTURES_SHOWN_MAX_BYTES) {
        skip(overBudget);
        continue;
      }
      shownBytes += file.bytes.length;
      images.push(image);
      showing.push(address);
      lines.push(
        shownPictureLine(images.length, address, artifact.name, image.mimeType, file.bytes.length)
      );
    } catch (error) {
      skip(`unavailable: ${messageFor(error)}`);
    }
  }
  return { lines, images, shown: showing };
}
