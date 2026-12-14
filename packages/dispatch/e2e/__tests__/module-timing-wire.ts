/** Job: a negative control of the module-timing tests must not repeat a mistake of the code it
 *  checks, so this module writes and finds timing frames with code that shares nothing with the
 *  producer (`e2e/tools/module-timing-preload.cjs`) or the reader's frame classification
 *  (`e2e/tools/module-timing-records.ts`), and a control re-signed here, or a framing assertion
 *  made here, cannot repeat either one's mistake. */
import { createHash } from "node:crypto";
import { stripVTControlCharacters } from "node:util";
import type {
  ModuleTimingBlock,
  ModuleTimingObservation,
  ModuleTimingRecord,
} from "../tools/module-timing-records";

const marker = "DISPATCH_E2E_MODULE_TIMING_";
type DefinitionKind = "CONTEXT" | "MANIFEST" | "RECORD" | "OBSERVATION";
interface WireFrame {
  kind: string;
  payload: string;
}
export type WireItem = Record<string, unknown>;
export interface WireBlock {
  header: WireItem;
  contexts: WireItem[];
  manifests: WireItem[];
  records: WireItem[];
  observations: WireItem[];
}

/** A block whose END covers the header and each payload exactly as given, in that order, each
 *  followed by LF, and counts each kind given. */
export function signFrames(header: string, frames: readonly WireFrame[]): string {
  const hash = createHash("sha256").update(`${header}\n`);
  for (const frame of frames) hash.update(`${frame.payload}\n`);
  const count = (kind: DefinitionKind) => frames.filter((frame) => frame.kind === kind).length;
  const footer = {
    sha256: hash.digest("hex"),
    contexts: count("CONTEXT"),
    manifests: count("MANIFEST"),
    records: count("RECORD"),
    observations: count("OBSERVATION"),
  };
  return `${[
    `${marker}BEGIN ${header}`,
    ...frames.map((frame) => `${marker}${frame.kind} ${frame.payload}`),
    `${marker}END ${JSON.stringify(footer)}`,
  ].join("\n")}\n`;
}

export function writeBlock(block: WireBlock): string {
  const frames = (kind: DefinitionKind, items: WireItem[]) =>
    items.map((item) => ({ kind, payload: JSON.stringify(item) }));
  return signFrames(JSON.stringify(block.header), [
    ...frames("CONTEXT", block.contexts),
    ...frames("MANIFEST", block.manifests),
    ...frames("RECORD", block.records),
    ...frames("OBSERVATION", block.observations),
  ]);
}

/** The wire form of a read block: each process identity and each distinct cache state once. */
export function encodeBlock(block: ModuleTimingBlock): WireBlock {
  const { records, observations, ...header } = block;
  const contexts = new Map<string, WireItem>();
  const manifests = new Map<string, WireItem>();
  const event = (item: ModuleTimingRecord | ModuleTimingObservation): WireItem => {
    const { role, pid, nodeVersion, workerIndex, parallelIndex, seq, ...payload } = item;
    const key = JSON.stringify([role, pid, nodeVersion, workerIndex, parallelIndex]);
    let context = contexts.get(key);
    if (!context) {
      context = {
        id: `context-${contexts.size}`,
        invocationId: block.invocationId,
        role,
        pid,
        nodeVersion,
        workerIndex,
        parallelIndex,
        ci: block.ci,
        provenance: block.provenance,
      };
      contexts.set(key, context);
    }
    return { ctx: context.id, seq, ...payload };
  };
  const wireRecords = records.map(event);
  const wireObservations = observations.map((item) => {
    const wire = event(item);
    if (item.event === "process-end") return { ...wire, gaps: [] };
    if (item.event !== "process-start") return wire;
    const { cacheEntries, ...rest } = wire;
    const id = createHash("sha256").update(JSON.stringify(cacheEntries)).digest("hex");
    manifests.set(id, { id, entries: cacheEntries });
    return { ...rest, cacheManifest: id, gaps: [] };
  });
  return {
    header,
    contexts: [...contexts.values()],
    manifests: [...manifests.values()],
    records: wireRecords,
    observations: wireObservations,
  };
}

/** Each frame of a log: a line whose message, once a GitHub Actions timestamp (and the
 *  `gh run view --log` job and step columns before it) and their one separating space are
 *  removed, begins with the marker. */
export function framedLines(log: string): WireFrame[] {
  const frames: WireFrame[] = [];
  for (const raw of log.split("\n")) {
    const line = stripVTControlCharacters(raw).replace(/\r$/, "");
    const columns = line.split("\t");
    const stamped = columns.length >= 3 ? columns.slice(2).join("\t") : line;
    const space = stamped.indexOf(" ");
    const stamp = space < 0 ? "" : stamped.slice(0, space);
    const message = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z$/.test(stamp)
      ? stamped.slice(space + 1)
      : line;
    if (!message.startsWith(marker)) continue;
    const kindEnd = message.indexOf(" ");
    frames.push({
      kind: message.slice(marker.length, kindEnd < 0 ? undefined : kindEnd),
      payload: kindEnd < 0 ? "" : message.slice(kindEnd + 1),
    });
  }
  return frames;
}

/** The wire parts of the first whole block of a log, as written, without validating them. */
export function readWire(log: string): WireBlock {
  const frames = framedLines(log);
  const begin = frames.findIndex((frame) => frame.kind === "BEGIN");
  const end = frames.findIndex((frame, index) => index > begin && frame.kind === "END");
  const header = frames[begin];
  if (!header || end < 0) throw new Error("No complete wire block");
  const items = (kind: DefinitionKind) =>
    frames
      .slice(begin + 1, end)
      .filter((frame) => frame.kind === kind)
      .map((frame) => JSON.parse(frame.payload) as WireItem);
  return {
    header: JSON.parse(header.payload) as WireItem,
    contexts: items("CONTEXT"),
    manifests: items("MANIFEST"),
    records: items("RECORD"),
    observations: items("OBSERVATION"),
  };
}
