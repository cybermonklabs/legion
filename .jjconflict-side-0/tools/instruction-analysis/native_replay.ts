import { createReadStream } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

type Data = Record<string, unknown>;
type Entry = Data & { type: string; id: string; parentId: string | null };
type Job = {
  journal: string;
  through_line: number;
  session_id: string;
  entry_id: string;
  origin: string;
  model: string;
  developer_messages: "system" | "user";
  headers: Record<string, string>;
  body: Data;
  proof: { prompt_sha256: string; loaded_passages: string[]; prompt_digest?: string };
  allow_sensitive?: boolean;
  transplant?: boolean;
};

type Tool = Data & { name: string; description: string; parameters: Data };

const MAX_PREFIX_BYTES = 128 * 1024 * 1024;
const MASKED = /\[redacted(?::| credential\]| oversized field\])/i;
const SECRET_KEY =
  /^(?:credentials?|authorization|sig|signature|token|secret|password|passwd|api[_-]?key|access[_-]?key|private[_-]?key)$/i;
const TOOL_KEYS: Record<string, true> = {
  name: true,
  description: true,
  parameters: true,
  strict: true,
  examples: true,
  deferLoading: true,
  lenientArgValidation: true,
  customFormat: true,
  customWireName: true,
};

class Refused extends Error {}

function need(condition: unknown, reason: string): asserts condition {
  if (!condition) throw new Refused(reason);
}

const object = (value: unknown): value is Data =>
  value !== null && typeof value === "object" && !Array.isArray(value);
const text = (value: unknown): value is string =>
  typeof value === "string" && value.trim().length > 0;
const identifier = (value: unknown): value is string =>
  typeof value === "string" && /^[A-Za-z0-9_-]{1,128}$/.test(value);

async function loadNative(root: string) {
  const module = (path: string) => import(pathToFileURL(resolve(root, path)).href);
  const session = (path: string) => module(`packages/coding-agent/src/session/${path}.ts`);
  try {
    const [
      anthropic,
      toolSchema,
      catalog,
      prompt,
      messages,
      context,
      entries,
      loader,
      migrations,
      capture,
      prune,
      patch,
    ] = await Promise.all([
      module("packages/ai/src/providers/anthropic.ts"),
      module("packages/ai/src/providers/anthropic-tool-schema.ts"),
      module("packages/catalog/src/models.ts"),
      session("append-only-system-prompt"),
      session("messages"),
      session("session-context"),
      session("session-entries"),
      session("session-loader"),
      session("session-migrations"),
      session("provider-request-capture"),
      session("tool-result-prunes"),
      module("packages/utils/src/entry-patches.ts"),
    ]);
    return {
      anthropic,
      toolSchema,
      catalog,
      prompt,
      messages,
      context,
      entries,
      loader,
      migrations,
      capture,
      prune,
      patch,
    };
  } catch {
    throw new Refused("native_dependencies_unavailable");
  }
}

type Native = Awaited<ReturnType<typeof loadNative>>;

async function readPrefix(file: string, through: number): Promise<string> {
  const chunks: Buffer[] = [];
  let line = 1;
  let size = 0;
  let terminated = false;
  const append = (chunk: Buffer) => {
    size += chunk.length;
    need(size <= MAX_PREFIX_BYTES, "journal_prefix_oversize");
    chunks.push(chunk);
  };
  try {
    read: for await (const chunk of createReadStream(file)) {
      let start = 0;
      for (let end = chunk.indexOf(10, start); end !== -1; end = chunk.indexOf(10, start)) {
        start = end + 1;
        if (line === through) {
          append(chunk.subarray(0, start));
          terminated = true;
          break read;
        }
        line++;
      }
      append(chunk);
    }
  } catch (error) {
    if (error instanceof Refused) throw error;
    throw new Refused("journal_unavailable");
  }
  need(line === through, "ancestry_incomplete");
  let raw: string;
  try {
    raw = new TextDecoder("utf-8", { fatal: true }).decode(
      chunks.length === 1 ? chunks[0] : Buffer.concat(chunks, size)
    );
  } catch {
    throw new Refused("ancestry_incomplete");
  }
  need(terminated || !raw.endsWith("\n"), "ancestry_incomplete");
  const end = terminated ? raw.length - 1 : raw.length;
  const start = raw.lastIndexOf("\n", end - 1) + 1;
  need(raw.slice(start, end).trimEnd().endsWith("}"), "ancestry_incomplete");
  return raw;
}

function onBranch(native: Native, raw: string, job: Job) {
  const parsed = native.loader.parseSessionContent(raw);
  const records: Entry[] = parsed.entries;
  need(
    !parsed.invalidHeader &&
      !parsed.malformedRecords &&
      records[0]?.type === "session" &&
      records[0].id === job.session_id,
    "ancestry_incomplete"
  );
  native.migrations.migrateToCurrentVersion(records);
  const byId = new Map<string, Entry>();
  for (const row of records.slice(1)) {
    need(object(row) && row.type !== "session", "ancestry_invalid");
    if (!identifier(row.id)) continue;
    need(!byId.has(row.id), "ancestry_invalid");
    byId.set(row.id, row);
  }
  const turn = records.at(-1);
  need(turn?.type === "message" && turn.id === job.entry_id, "decisive_not_completed");
  const path: Entry[] = native.entries.branchPath(turn, byId, {
    crossed: () => {
      throw new Refused("ancestry_incomplete");
    },
  });
  need(path.length >= 2 && path[0].parentId === null, "ancestry_invalid");
  const relevant = new Set(path.map((row) => row.id));
  for (const row of records) {
    if (row?.type === "custom" && row.customType === "tool_result_prune") {
      need(native.prune.isToolResultPruneData(row.data), "journal_prune_unsupported");
    }
  }
  native.prune.applyToolResultPrunes(records, byId);
  native.patch.applyEntryPatches(records, {
    targets: byId,
    onSkip: ({ entryId }: { entryId?: string }) => {
      need(entryId && !relevant.has(entryId), "journal_patch_unsupported");
    },
  });
  const action = turn.message;
  need(
    object(action) &&
      action.role === "assistant" &&
      Array.isArray(action.content) &&
      action.content.some(
        (block) =>
          object(block) &&
          (block.type === "toolCall" || (block.type === "text" && text(block.text)))
      ) &&
      (action.stopReason === "stop" ||
        action.stopReason === "toolUse" ||
        action.stopReason === "length"),
    "decisive_not_completed"
  );
  need(
    job.transplant === true ||
      (action.provider === "anthropic" &&
        action.api === "anthropic-messages" &&
        action.model === job.model),
    "route_unsupported"
  );
  return { path: path.slice(0, -1), action };
}

function declarations(native: Native, path: Entry[], proof: Job["proof"]) {
  let marker: string | undefined;
  const prompts = new Map<string, string[]>();
  const definitions = new Map<string, Data>();
  for (const row of path) {
    if (row.type !== "custom") continue;
    switch (row.customType) {
      case "system-prompt-digest":
        need(text(row.data), "prompt_missing");
        marker = row.data;
        break;
      case "system-prompt":
        if (object(row.data) && row.data.modelKey === undefined) {
          const { digest, blocks } = row.data;
          need(text(digest) && Array.isArray(blocks) && blocks.every(text), "prompt_missing");
          const previous = prompts.get(digest);
          need(!previous || Bun.deepEquals(previous, blocks), "proof_mismatch");
          prompts.set(digest, blocks);
        }
        break;
      case "tool-definitions": {
        need(Array.isArray(row.data), "tools_missing");
        const seen = new Set<string>();
        for (const def of row.data) {
          need(object(def) && identifier(def.name) && !seen.has(def.name), "tools_missing");
          seen.add(def.name);
          definitions.set(def.name, def);
        }
        break;
      }
    }
  }
  const blocks = marker && prompts.get(marker);
  need(blocks && blocks.length, "prompt_missing");
  need(native.prompt.systemPromptDigest(blocks) === marker, "prompt_digest_unverified");
  const digest = new Bun.CryptoHasher("sha256").update(JSON.stringify(blocks)).digest("hex");
  need(
    proof.prompt_sha256 === digest &&
      (proof.prompt_digest === undefined || proof.prompt_digest === marker),
    "proof_mismatch"
  );
  return { definitions, system: blocks.map((text) => ({ type: "text", text })) };
}

function toollist(action: Data, definitions: Map<string, Data>, headers: Job["headers"]) {
  const controls = action.requestControls;
  const roster = object(controls) ? controls.tools : undefined;
  need(object(roster), "tool_roster_missing");
  const uniqueNames = (names: unknown): names is string[] =>
    Array.isArray(names) && names.every(identifier) && new Set(names).size === names.length;
  const { declared, active, deferred } = roster;
  need(
    uniqueNames(declared) && uniqueNames(active) && uniqueNames(deferred),
    "tool_roster_missing"
  );
  const names = new Set(declared);
  const activeSet = new Set(active);
  const deferredSet = new Set(deferred);
  need(
    active.every((name) => names.has(name)) &&
      deferred.every((name) => names.has(name)) &&
      declared.every((name) => activeSet.has(name) !== deferredSet.has(name)),
    "tool_roster_invalid"
  );
  const betas = headers["anthropic-beta"]?.split(",").map((value) => value.trim());
  need(
    !deferred.length || betas?.includes("mid-conversation-tool-changes-2026-07-01"),
    "unsupported_tool_roster"
  );
  const tools: Tool[] = declared.map((name) => {
    const def = definitions.get(name);
    need(def && typeof def.description === "string" && object(def.parameters), "tools_missing");
    need(
      Object.keys(def).every((key) => Object.hasOwn(TOOL_KEYS, key)) &&
        (def.strict === undefined || typeof def.strict === "boolean"),
      "tools_unsupported"
    );
    return { ...def, name, description: def.description, parameters: def.parameters };
  });
  return { tools, deferred: deferredSet };
}

function retained(path: Entry[]) {
  need(!path.some((row) => row.type === "reset_boundary"), "history_context_unknown");
  const cut = path.findLastIndex((row) => row.type === "compaction");
  if (cut < 0) return { entries: path, summary: null };
  const boundary = path[cut];
  const { summary } = boundary;
  need(text(summary) && !/^\[.*(?:summary|compacted).*\]$/i.test(summary), "summary_missing");
  const summaryEntry = {
    id: boundary.id,
    type: "message",
    parentId: null,
    timestamp: boundary.timestamp,
    message: {
      role: "user",
      attribution: "agent",
      content: summary,
      timestamp: Date.parse(String(boundary.timestamp)),
    },
  };
  return { entries: [summaryEntry, ...path.slice(cut + 1)], summary };
}

const anthropicId = (value: unknown) =>
  typeof value === "string" ? value.replace(/[^A-Za-z0-9_-]/g, "_").slice(0, 64) : value;

function portable(input: Data, transplant: boolean): Data {
  let message = input;
  if (transplant) {
    const { providerPayload: _payload, providerMetadata: _metadata, ...rest } = message;
    message = rest;
    if (message.role === "toolResult")
      message = { ...message, toolCallId: anthropicId(message.toolCallId) };
  }
  need(!message.providerPayload && !message.providerMetadata, "provider_history_unsupported");
  if (message.role !== "assistant") {
    need(
      (message.role === "user" || message.role === "developer" || message.role === "toolResult") &&
        (typeof message.content === "string" ||
          (Array.isArray(message.content) &&
            message.content.every(
              (block) => object(block) && block.type === "text" && typeof block.text === "string"
            ))),
      "content_unsupported"
    );
    return message;
  }
  need(Array.isArray(message.content), "content_unsupported");
  const content: Data[] = [];
  for (const block of message.content) {
    need(object(block), "content_unsupported");
    switch (block.type) {
      case "thinking":
        if (block.narration === true) {
          need(typeof block.thinking === "string", "content_unsupported");
          content.push({ type: "text", text: block.thinking });
        }
        break;
      case "redactedThinking":
        need(typeof block.data === "string", "content_unsupported");
        break;
      case "text":
        need(typeof block.text === "string", "content_unsupported");
        content.push(block);
        break;
      case "toolCall": {
        let call = block;
        if (transplant) {
          const { rawBlock: _raw, providerMetadata: _metadata, ...rest } = block;
          call = { ...rest, id: anthropicId(block.id) };
        }
        need(
          identifier(call.id) &&
            identifier(call.name) &&
            object(call.arguments) &&
            !call.rawBlock &&
            !call.providerMetadata,
          "tool_history_invalid"
        );
        content.push(call);
        break;
      }
      default:
        throw new Refused("provider_history_unsupported");
    }
  }
  need(
    content.length || message.stopReason === "error" || message.stopReason === "aborted",
    "provider_history_unsupported"
  );
  return { ...message, content };
}

function visible(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(visible);
  if (!object(value) || value.type === "tool_use") return [];
  return visible(value.text ?? value.content);
}

async function reconstruct(native: Native, job: Job) {
  const { path, action } = onBranch(native, await readPrefix(job.journal, job.through_line), job);
  const model = native.catalog.getBundledModel("anthropic", job.model);
  need(
    model && model.id === job.model && model.api === "anthropic-messages",
    "native_model_missing"
  );
  const { system, definitions } = declarations(native, path, job.proof);
  const { tools, deferred } = toollist(action, definitions, job.headers);
  const toolFields = native.toolSchema.anthropicWireToolFields(
    native.toolSchema.anthropicToolsRequest(model, job.origin),
    tools
  );
  const wireTools = tools.map(({ name, description }, index) => {
    const { inputSchema, strict, eagerInputStreaming } = toolFields[index];
    return {
      name,
      description,
      input_schema: inputSchema,
      ...(eagerInputStreaming !== undefined ? { eager_input_streaming: eagerInputStreaming } : {}),
      ...(strict ? { strict: true } : {}),
      ...(deferred.has(name) ? { defer_loading: true } : {}),
    };
  });
  const { entries, summary } = retained(path);
  const effectiveModel = {
    ...model,
    compat: { ...model.compat, supportsMidConversationSystem: job.developer_messages === "system" },
  };
  const context = native.context.buildSessionContext(entries, entries.at(-1)?.id, undefined, {
    model: effectiveModel,
  });
  const messages = native.messages
    .convertToLlm(context.messages)
    .map((message: Data) => portable(message, job.transplant === true));
  need(messages.length, "history_context_unknown");
  const wire: Data[] = native.anthropic.convertAnthropicMessages(messages, effectiveModel, false, {
    dropAllThinking: true,
  });
  if (summary !== null)
    need(
      wire[0]?.role === "user" && visible(wire[0].content).includes(summary),
      "summary_not_retained"
    );
  need(wire.length && wire.at(-1)?.role !== "assistant", "history_context_unknown");
  const { decodedCaptureRefusal, requestCaptureSecretKind } = native.capture;
  const redact = (value: unknown): unknown => {
    if (typeof value === "string")
      return requestCaptureSecretKind(value)
        ? value
            .split("\n")
            .map((line) => (requestCaptureSecretKind(line) ? "[redacted credential]" : line))
            .join("\n")
        : value;
    if (Array.isArray(value)) return value.map(redact);
    if (!object(value)) return value;
    return Object.fromEntries(
      Object.entries(value).map(([key, entry]) => [
        key,
        SECRET_KEY.test(key) ? "[REDACTED:named_secret]" : redact(entry),
      ])
    );
  };
  const body = {
    model: job.model,
    system,
    messages: job.allow_sensitive === true ? redact(wire) : wire,
    ...(wireTools.length ? { tools: wireTools } : {}),
    ...job.body,
  };
  const serialized = JSON.stringify(body);
  const safe = (value: unknown, masked = true): boolean => {
    if (typeof value === "string")
      return !(masked && MASKED.test(value)) && !requestCaptureSecretKind(value);
    if (Array.isArray(value)) return value.every((entry) => safe(entry, masked));
    return (
      !object(value) ||
      Object.entries(value).every(([key, entry]) => safe(key, masked) && safe(entry, masked))
    );
  };
  need(
    safe(job.headers) &&
      safe(job.proof.loaded_passages) &&
      safe(body, job.allow_sensitive !== true) &&
      !decodedCaptureRefusal(body, []) &&
      !requestCaptureSecretKind(serialized),
    "content_sensitive"
  );
  const passages = visible([...system, ...wire]);
  need(
    job.proof.loaded_passages.every((required) =>
      passages.some((value) => value.includes(required))
    ),
    "passage_missing"
  );
  return serialized;
}

try {
  const job: Job = JSON.parse(await Bun.stdin.text());
  const native = await loadNative(process.argv[2]);
  const body = await reconstruct(native, job);
  process.stdout.write(`ok\n${body}`);
} catch (error) {
  const reason = error instanceof Refused ? error.message : "native_bridge_error";
  process.stdout.write(`excluded\n${reason}`);
}
