import { DISPATCH_SETTINGS } from "@legion/contracts";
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

type Setting = (typeof DISPATCH_SETTINGS)[keyof typeof DISPATCH_SETTINGS];
type SettingListRow = { setting: string; scope: Setting["scope"]; value?: unknown; error?: string };

function route(path: string, project: string | undefined, repo?: string): string {
  let result = `/api/v1${path}`.replace("{key}", encodeURIComponent(project ?? ""));
  if (repo !== undefined) {
    const parts = repo.split("/");
    result = result
      .replace("{owner}", encodeURIComponent(parts[0] as string))
      .replace("{repo}", encodeURIComponent(parts[1] as string));
  }
  return result;
}

async function readSetting(
  context: CommandContext,
  setting: Setting,
  project?: string,
  read: (path: string) => Promise<RouteAnswer> = (path) => context.client.readRoute(path)
): Promise<unknown> {
  const answer = await read(route(setting.read, project));
  if (!("payload" in answer)) throw new Error("Dispatch returned a non-JSON setting.");
  if ("projectField" in setting) {
    if (!Array.isArray(answer.payload))
      throw new Error("Dispatch returned an invalid project list.");
    const found = answer.payload.find((item: unknown) => {
      const record = asObject(item);
      if (record === null) return false;
      const { key, project: rowProject } = record;
      return key === project || rowProject === project;
    });
    const row = asObject(found);
    if (row === null) throw new Error(`Project ${project} was not found.`);
    return row[setting.projectField] ?? ("readDefault" in setting ? setting.readDefault : null);
  }
  return answer.payload;
}

export async function configCommand(context: CommandContext): Promise<DispatchToolResult> {
  const action = stringArg(context.args, "action");
  const value = optionalString(context.args, "value");
  const project = optionalString(context.args, "project");
  try {
    if (action === "list") {
      const entries = Object.entries(DISPATCH_SETTINGS);
      const rows: SettingListRow[] = new Array(entries.length);
      const reads = new Map<string, Promise<RouteAnswer>>();
      const readRoute = (path: string): Promise<RouteAnswer> => {
        let answer = reads.get(path);
        if (answer === undefined) {
          answer = context.client.readRoute(path);
          reads.set(path, answer);
        }
        return answer;
      };
      let next = 0;
      let read = 0;
      const worker = async (): Promise<void> => {
        while (next < entries.length) {
          const index = next++;
          const [key, setting] = entries[index] as (typeof entries)[number];
          const row: SettingListRow = { setting: key, scope: setting.scope };
          rows[index] = row;
          if (setting.scope === "project" && project === undefined) continue;
          try {
            row.value = await readSetting(context, setting, project, readRoute);
            read++;
          } catch (error) {
            const refusal = refusalWithCode(error);
            row.error = refusal instanceof Error ? refusal.message : String(refusal);
          }
        }
      };
      await Promise.all(Array.from({ length: Math.min(8, entries.length) }, () => worker()));
      return {
        text: JSON.stringify(rows, null, 2),
        details: { settings: rows },
        ...(project === undefined
          ? { warnings: ["Use --project KEY to read project settings."] }
          : {}),
        refused: read === 0,
      };
    }
    const name = stringArg(context.args, "setting");
    const [settingName = "", ...sourceParts] = name.split("/");
    const setting = DISPATCH_SETTINGS[settingName as keyof typeof DISPATCH_SETTINGS];
    if (action === "get") {
      const result = await readSetting(context, setting, project);
      return { text: JSON.stringify(result, null, 2), details: { setting: name, value: result } };
    }
    if (!("write" in setting)) throw new Error(setting.readOnlyReason);
    let method: "PUT" | "DELETE" = "PUT";
    let body: Record<string, unknown> = { actor: context.actor };
    let repo: string | undefined;
    if (setting.shape === "source") {
      repo = sourceParts.join("/");
      if (action === "unset") method = "DELETE";
      else body[setting.field] = value;
    } else if (setting.shape === "object") {
      if (action === "unset") method = "DELETE";
      else {
        // Only the setting's own fields go out (configProblem refuses any other key), so no key
        // of the value can stand beside actor and name another writer.
        const parsed = JSON.parse(value as string) as Record<string, unknown>;
        body = Object.fromEntries(
          setting.fields
            .filter((field) => Object.hasOwn(parsed, field))
            .map((field) => [field, parsed[field]])
        );
        body.actor = context.actor;
      }
    } else if (action === "unset") {
      if (setting.unset === "delete") method = "DELETE";
      else body[setting.field] = null;
    } else if (setting.shape === "boolean") {
      if (value === "false") method = "DELETE";
    } else body[setting.field] = value;
    let path = route(setting.write, project, repo);
    if ("sessionQuery" in setting && (setting.sessionQuery === "always" || method === "DELETE")) {
      path += `?session=${encodeURIComponent(context.actor.id)}`;
    }
    const answer = await context.client.sendRoute(method, path, JSON.stringify(body));
    const noContent =
      method === "DELETE" && "noContentOnDelete" in setting && setting.noContentOnDelete;
    const payload = "payload" in answer ? answer.payload : null;
    const object = asObject(payload);
    const negotiatedEmpty =
      noContent &&
      answer.status === 200 &&
      object !== null &&
      Object.hasOwn(object, "value") &&
      object.value === null &&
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
      { text: JSON.stringify(result, null, 2), details: { setting: name, value: result } },
      payload
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
}
