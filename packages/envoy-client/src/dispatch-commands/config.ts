import {
  DISPATCH_SETTINGS,
  type DispatchSetting,
  dispatchSettingWriteMethods,
} from "@legion/contracts";
import type { RouteAnswer } from "../dispatch-http";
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

const PAGE_LIMIT = 200;

type RouteReader = (path: string) => Promise<RouteAnswer>;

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

async function readJSON(read: RouteReader, path: string): Promise<unknown> {
  const answer = await read(path);
  if (!("payload" in answer)) throw new Error("Dispatch returned a non-JSON setting.");
  return answer.payload;
}

async function readEveryPage(read: RouteReader, path: string): Promise<unknown[]> {
  const rows: unknown[] = [];
  const query = path.includes("?") ? "&" : "?";
  for (;;) {
    const page = asObject(
      await readJSON(read, `${path}${query}limit=${PAGE_LIMIT}&offset=${rows.length}`)
    );
    const { items, total } = page ?? {};
    if (!Array.isArray(items) || typeof total !== "number")
      throw new Error("Dispatch returned an invalid list.");
    rows.push(...items);
    if (items.length === 0 || rows.length >= total) return rows;
  }
}

async function readSetting(
  context: CommandContext,
  setting: DispatchSetting,
  project?: string,
  read: RouteReader = (path) => context.client.readRoute(path)
): Promise<unknown> {
  const path = route(setting.read, project);
  if (!setting.paged) return await readJSON(read, path);
  const rows = await readEveryPage(read, path);
  if (setting.projectField === undefined) return rows;
  const row = asObject(
    rows.find((candidate) => {
      const { key } = asObject(candidate) ?? {};
      return key === project;
    })
  );
  if (row === null) throw new Error(`Project ${project} was not found.`);
  return row[setting.projectField] ?? null;
}

export async function configCommand(context: CommandContext): Promise<DispatchToolResult> {
  const action = stringArg(context.args, "action");
  const value = optionalString(context.args, "value");
  const project = optionalString(context.args, "project");
  try {
    if (action === "list") {
      const entries = Object.entries(DISPATCH_SETTINGS);
      const reads = new Map<string, Promise<RouteAnswer>>();
      const readRoute: RouteReader = (path) => {
        let answer = reads.get(path);
        if (answer === undefined) {
          answer = context.client.readRoute(path);
          reads.set(path, answer);
        }
        return answer;
      };
      const rows = await Promise.all(
        entries.map(async ([key, setting]): Promise<SettingListRow> => {
          const row: SettingListRow = { setting: key, scope: setting.scope };
          if (setting.scope === "project" && project === undefined) return row;
          try {
            row.value = await readSetting(context, setting, project, readRoute);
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
      const result = await readSetting(context, setting, project);
      return { text: JSON.stringify(result, null, 2), details: { setting: name, value: result } };
    }
    if (setting.shape === "readonly") throw new Error(setting.readOnlyReason);
    const methods = dispatchSettingWriteMethods(setting);
    const [write = "PUT"] = methods;
    const method = action === "unset" && methods.includes("DELETE") ? "DELETE" : write;
    const unsets = action === "unset" || (setting.shape === "boolean" && value === "false");
    let body: Record<string, unknown> = { actor: context.actor };
    let repo: string | undefined;
    if (setting.shape === "source") {
      repo = sourceParts.join("/");
      if (action !== "unset") body[setting.field] = value;
    } else if (setting.shape === "object") {
      if (action !== "unset") {
        const parsed = JSON.parse(value as string) as Record<string, unknown>;
        body = Object.fromEntries(
          setting.fields
            .filter((field) => Object.hasOwn(parsed, field))
            .map((field) => [field, parsed[field]])
        );
        // biome-ignore lint/complexity/useLiteralKeys: Claude Envoy's tsconfig requires bracket access on an index signature.
        body["actor"] = context.actor;
      }
    } else if (setting.shape === "boolean") {
      body[setting.projectField] = !unsets;
    } else if (action === "unset") {
      if (setting.unset === "null") body[setting.field] = null;
    } else body[setting.field] = value;
    let path = route(setting.write, project, repo);
    if (setting.sessionQuery === "always" || (setting.sessionQuery === "unset" && unsets)) {
      path += `?session=${encodeURIComponent(context.actor.id)}`;
    }
    const answer = await context.client.sendRoute(method, path, JSON.stringify(body));
    const noContent = method === "DELETE" && setting.noContentOnDelete === true;
    const payload = "payload" in answer ? answer.payload : null;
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
    let result: unknown = noContent ? null : payload;
    if (!noContent && object !== null && Object.hasOwn(object, "write_recipients")) {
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
