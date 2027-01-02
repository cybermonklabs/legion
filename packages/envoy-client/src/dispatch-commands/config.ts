import {
  DISPATCH_SETTINGS,
  type DispatchSetting,
  dispatchSettingWriteMethods,
} from "@legion/contracts";
import type { ProjectRead, ProjectSource } from "@legion/contracts/dispatch-api-v2";
import { canonicalRepo } from "@legion/contracts/repo";
import { everyRow, type ListPage } from "@legion/contracts/whole-list";
import { type DispatchClient, DispatchServiceError, LIST_KEPT_CHANGING } from "../dispatch-http";
import {
  asObject,
  type CommandContext,
  type DispatchToolResult,
  optionalString,
  stringArg,
} from "./context";
import { refusalWithCode } from "./failures";
import { withWriteRecipients } from "./results";

type SettingListRow = {
  setting: string;
  scope: DispatchSetting["scope"];
  value?: unknown;
  error?: string;
};

type SettingReader = (path: string, setting: DispatchSetting) => Promise<unknown>;

function route(path: string, project: string | undefined, repo?: string): string {
  let result = path.replace("{key}", encodeURIComponent(project ?? ""));
  if (repo !== undefined) {
    const parts = repo.split("/");
    result = result
      .replace("{owner}", encodeURIComponent(parts[0] as string))
      .replace("{repo}", encodeURIComponent(parts[1] as string));
  }
  return result;
}

async function readJSON(client: DispatchClient, path: string): Promise<unknown> {
  const answer = await client.readRoute(path);
  if (!("payload" in answer)) throw new Error("Dispatch returned a non-JSON setting.");
  return answer.payload;
}

function settingReader(client: DispatchClient): SettingReader {
  return (path, setting) => {
    if (setting.list === undefined) return readJSON(client, path);
    const query = path.includes("?") ? "&" : "?";
    return everyRow(
      async ({ limit, offset }) =>
        (await readJSON(
          client,
          `${path}${query}limit=${limit}&offset=${offset}`
        )) as ListPage<unknown>,
      (row) => String(asObject(row)?.["key"]),
      LIST_KEPT_CHANGING
    );
  };
}

function sourcesIn(answer: unknown): readonly ProjectSource[] {
  return (answer as Pick<ProjectRead, "sources">).sources ?? [];
}

async function readSetting(
  read: SettingReader,
  setting: DispatchSetting,
  project?: string
): Promise<unknown> {
  const answer = await read(route(setting.read, project), setting);
  if (setting.shape === "object") return asObject(answer)?.[setting.field] ?? null;
  if (setting.shape === "member") {
    const part = asObject(asObject(answer)?.[setting.field]);
    return part === null ? null : { project, ...part };
  }
  if (setting.shape === "source") {
    return sourcesIn(answer).flatMap(({ repo, [setting.part]: part }) =>
      part === null ? [] : [{ project, repo, ...part }]
    );
  }
  if (setting.list !== "projects") return answer;
  const row = asObject(
    (answer as readonly unknown[]).find((candidate) => {
      const { key } = asObject(candidate) ?? {};
      return key === project;
    })
  );
  if (row === null) throw new Error(`Project ${project} was not found.`);
  return row[setting.field] ?? null;
}

interface SourceWrite {
  readonly method: "PUT" | "DELETE";
  readonly parts: Readonly<Record<string, { readonly branch: string } | null>>;
}

async function sourceWrite(
  client: DispatchClient,
  setting: Extract<DispatchSetting, { readonly shape: "source" }>,
  project: string,
  repo: string,
  branch: string | undefined
): Promise<SourceWrite> {
  const { part } = setting;
  const other = part === "architecture" ? "spec" : "architecture";
  const [owner = "", name = ""] = repo.split("/");
  const canonical = canonicalRepo(owner, name);
  const held = sourcesIn(await readJSON(client, route(setting.read, project))).find(
    (source) => source.repo === canonical
  );
  const kept = held?.[other];
  const keeps = kept ? { branch: kept.branch } : null;
  if (branch !== undefined) return { method: "PUT", parts: { [part]: { branch }, [other]: keeps } };
  if (keeps === null) return { method: "DELETE", parts: {} };
  if (held?.[part] === null) {
    throw new DispatchServiceError(
      "SOURCE_NOT_FOUND",
      404,
      `no ${part} source from ${canonical} configured for ${project}`
    );
  }
  return { method: "PUT", parts: { [part]: null, [other]: keeps } };
}

function writtenPart(answer: unknown, field: string): Record<string, unknown> {
  const { [field]: part, write_recipients } = asObject(answer) ?? {};
  return { ...asObject(part), ...(write_recipients === undefined ? {} : { write_recipients }) };
}

function unsetAnswer(answer: unknown): unknown {
  const { write_recipients } = asObject(answer) ?? {};
  return write_recipients === undefined ? null : { value: null, write_recipients };
}

export async function configCommand(context: CommandContext): Promise<DispatchToolResult> {
  const action = stringArg(context.args, "action");
  const value = optionalString(context.args, "value");
  const project = optionalString(context.args, "project");
  const read = settingReader(context.client);
  try {
    if (action === "list") {
      const entries = Object.entries(DISPATCH_SETTINGS);
      const reads = new Map<string, Promise<unknown>>();
      const readOnce: SettingReader = (path, setting) => {
        let answer = reads.get(path);
        if (answer === undefined) {
          answer = read(path, setting);
          reads.set(path, answer);
        }
        return answer;
      };
      const rows = await Promise.all(
        entries.map(async ([key, setting]): Promise<SettingListRow> => {
          const row: SettingListRow = { setting: key, scope: setting.scope };
          if (setting.scope === "project" && project === undefined) return row;
          try {
            row.value = await readSetting(readOnce, setting, project);
          } catch (error) {
            const refusal = refusalWithCode(error);
            row.error = refusal instanceof Error ? refusal.message : String(refusal);
          }
          return row;
        })
      );
      return {
        text: JSON.stringify(rows, null, 2),
        details: { settings: rows },
        ...(project === undefined
          ? { warnings: ["Use --project KEY to read project settings."] }
          : {}),
        refused: !rows.some((row) => "value" in row),
      };
    }
    const name = stringArg(context.args, "setting");
    const [settingName = "", ...sourceParts] = name.split("/");
    const setting: DispatchSetting =
      DISPATCH_SETTINGS[settingName as keyof typeof DISPATCH_SETTINGS];
    if (action === "get") {
      const result = await readSetting(read, setting, project);
      return { text: JSON.stringify(result, null, 2), details: { setting: name, value: result } };
    }
    if (setting.shape === "readonly") throw new Error(setting.readOnlyReason);
    const methods = dispatchSettingWriteMethods(setting);
    const [write = "PUT"] = methods;
    let method = action === "unset" && methods.includes("DELETE") ? "DELETE" : write;
    const unsets = action === "unset" || (setting.shape === "boolean" && value === "false");
    const body: Record<string, unknown> = { actor: context.actor };
    let repo: string | undefined;
    if (setting.shape === "source") {
      repo = sourceParts.join("/");
      const sent = await sourceWrite(
        context.client,
        setting,
        project as string,
        repo,
        action === "unset" ? undefined : value
      );
      method = sent.method;
      Object.assign(body, sent.parts);
    } else if (setting.shape === "object") {
      body[setting.field] = action === "unset" ? null : JSON.parse(value as string);
    } else if (setting.shape === "member") {
      body[setting.field] = action === "unset" ? null : { [setting.member]: value };
    } else if (setting.shape === "boolean") {
      body[setting.field] = !unsets;
    } else if (action === "unset") {
      if (setting.unset === "null") body[setting.field] = null;
    } else body[setting.field] = value;
    let path = route(setting.write, project, repo);
    if (setting.sessionQuery === "always" || (setting.sessionQuery === "unset" && unsets)) {
      path += `?session=${encodeURIComponent(context.actor.id)}`;
    }
    const answer = await context.client.sendRoute(method, path, JSON.stringify(body));
    const noContent = method === "DELETE" && setting.noContentOnDelete === true;
    const answered = "payload" in answer ? answer.payload : null;
    const unsetPart =
      action === "unset" &&
      (setting.shape === "object" ||
        setting.shape === "member" ||
        (setting.shape === "source" && method === "PUT"));
    let payload = answered;
    if (unsetPart) payload = unsetAnswer(answered);
    else if (setting.shape === "object") payload = writtenPart(answered, setting.field);
    else if (setting.shape === "member") {
      payload = { project, ...writtenPart(answered, setting.field) };
    }
    const object = asObject(payload);
    const { value: payloadValue } = object ?? {};
    const negotiatedEmpty =
      noContent &&
      answer.status === 200 &&
      object !== null &&
      Object.hasOwn(object, "value") &&
      payloadValue === null &&
      Object.hasOwn(object, "write_recipients");
    const expected = noContent
      ? (answer.status === 204 && "body" in answer && answer.body.length === 0) || negotiatedEmpty
      : answer.status === 200 && "payload" in answer;
    if (!expected) {
      throw new Error(
        `Dispatch returned an unexpected response (${answer.status}); the write may have taken effect. Read the setting before retrying.`
      );
    }
    const removed = noContent || unsetPart;
    let result: unknown = removed ? null : payload;
    if (!removed && object !== null && Object.hasOwn(object, "write_recipients")) {
      const { write_recipients: _recipients, ...value } = object;
      result = value;
    }
    return withWriteRecipients(
      {
        text: JSON.stringify(payload, null, 2),
        details: { setting: name, value: result },
      },
      payload,
      { json: true }
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
}
