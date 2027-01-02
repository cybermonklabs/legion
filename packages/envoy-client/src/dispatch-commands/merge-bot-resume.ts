import type { DispatchToolResult, SessionContext } from "./context";
import { mergeBotStateCommand } from "./merge-bot-stop";

export function mergeBotResumeCommand(context: SessionContext): Promise<DispatchToolResult> {
  return mergeBotStateCommand(context, "dispatch merge-bot-resume", (client, repo, reason) =>
    client.mergeBotResume(repo, reason)
  );
}
