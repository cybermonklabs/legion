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

type Setting = (typeof DISPATCH_SETTINGS)[keyof typeof DISPATCH_SETTINGS];
type SettingListRow = { setting: string; scope: Setting["scope"]; value?: unknown; error?: string };

function route(path: string, project: string | undefined, repo?: string): string {
  let result = `/api/v1${path}`.replace("{key}", encodeURIComponent(project ?? ""));
  if (repo !== undefined) {
    const parts = repo.split("/");
    if (parts.length !== 2 || parts.some((part) => !part || part === "." || part === "..")) {
      throw new Error("A source must name its repository as owner/name.");
    }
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
    return (
      row[setting.projectField] ?? (setting.projectField === "rank_order" ? "priority_first" : null)
    );
  }
  return answer.payload;
}

export async function configCommand(context: CommandContext): Promise<DispatchToolResult> {
  const action = stringArg(context.args, "action");
  const name = optionalString(context.args, "setting");
  const value = optionalString(context.args, "value");
  const project = optionalString(context.args, "project");
  try {
    if (action === "list") {
      if (name !== undefined || value !== undefined)
        throw new Error("list takes no setting or value.");
      const rows: SettingListRow[] = [];
      const reads = new Map<string, Promise<RouteAnswer>>();
      const readRoute = (path: string): Promise<RouteAnswer> => {
        let answer = reads.get(path);
        if (answer === undefined) {
          answer = context.client.readRoute(path);
          reads.set(path, answer);
        }
        return answer;
      };
      let read = 0;
      for (const [key, setting] of Object.entries(DISPATCH_SETTINGS)) {
        const row: SettingListRow = {
          setting: key,
          scope: setting.scope,
        };
        if (setting.scope === "project" && project === undefined) {
          rows.push(row);
          continue;
        }
        try {
          row.value = await readSetting(context, setting, project, readRoute);
          read++;
        } catch (error) {
          const refusal = refusalWithCode(error);
          row.error = refusal instanceof Error ? refusal.message : String(refusal);
        }
        rows.push(row);
      }
      return {
        text: JSON.stringify(rows, null, 2),
        details: { settings: rows },
        ...(project === undefined
          ? { warnings: ["Use --project KEY to read project settings."] }
          : {}),
        refused: read === 0,
      };
    }
    if (!name) throw new Error(`${action} requires a setting.`);
    const [settingName = "", ...sourceParts] = name.split("/");
    const setting = DISPATCH_SETTINGS[settingName as keyof typeof DISPATCH_SETTINGS] as
      | Setting
      | undefined;
    if (!Object.hasOwn(DISPATCH_SETTINGS, settingName) || !setting)
      throw new Error(`Unknown setting ${name}.`);
    if (setting.scope === "project" && !project)
      throw new Error(`${settingName} requires --project.`);
    if (setting.scope === "deployment" && optionalString(context.args, "project"))
      throw new Error(`${settingName} is a deployment setting and takes no --project.`);
    if (action === "get") {
      if (value !== undefined || sourceParts.length) throw new Error("get takes only a setting.");
      const result = await readSetting(context, setting, project);
      return { text: JSON.stringify(result, null, 2), details: { setting: name, value: result } };
    }
    if (action !== "set" && action !== "unset") throw new Error(`Unknown config action ${action}.`);
    if ((action === "set") !== (value !== undefined))
      throw new Error("set requires a value; unset takes none.");
    if (setting.shape === "readonly") throw new Error(`${settingName} is read-only in Dispatch.`);
    if (action === "unset" && setting.unset === "unsupported")
      throw new Error(`${settingName} cannot be unset by Dispatch.`);
    let method: "PUT" | "DELETE" = "PUT";
    let body: Record<string, unknown> = { actor: context.actor };
    let repo: string | undefined;
    if (setting.shape === "source") {
      repo = sourceParts.join("/");
      if (!repo) throw new Error(`Use ${settingName}/owner/name to name a source.`);
      if (action === "unset") method = "DELETE";
      else body[setting.field] = value;
    } else {
      if (sourceParts.length) throw new Error(`Unexpected path after ${settingName}.`);
      if (action === "unset") {
        if (setting.unset === "delete") method = "DELETE";
        else body[setting.field] = setting.unset === "empty-array" ? [] : null;
      } else if (setting.shape === "boolean") {
        if (value !== "true" && value !== "false") throw new Error("Expected true or false.");
        if (value === "false") method = "DELETE";
      } else if (setting.shape === "json" || setting.shape === "object") {
        const parsed: unknown = JSON.parse(value as string);
        if (setting.shape === "object") {
          if (!parsed || typeof parsed !== "object" || Array.isArray(parsed))
            throw new Error("Expected a JSON object.");
          body = { ...parsed, actor: context.actor };
        } else body[setting.field] = parsed;
      } else body[setting.field] = value;
    }
    let path = route(setting.write, project, repo);
    if ("sessionQuery" in setting && (setting.sessionQuery === "always" || method === "DELETE")) {
      path += `?session=${encodeURIComponent(context.actor.id)}`;
    }
    let status = 0;
    const answer = await context.client.sendRoute(method, path, JSON.stringify(body), (value) => {
      status = value;
    });
    const noContent =
      method === "DELETE" && "noContentOnDelete" in setting && setting.noContentOnDelete;
    const expectedStatus = noContent ? 204 : 200;
    if (status !== expectedStatus || (noContent ? !("body" in answer) : !("payload" in answer))) {
      throw new Error(
        `Dispatch returned an unexpected response (${status}); the write may have taken effect. Read the setting before retrying.`
      );
    }
    const result = "payload" in answer ? answer.payload : null;
    return { text: JSON.stringify(result, null, 2), details: { setting: name, value: result } };
  } catch (error) {
    throw refusalWithCode(error);
  }
}
