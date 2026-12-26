import type { CommandContext, PiApi } from "@legion/pi-shared/pi-types";
import { copyToClipboard } from "@oh-my-pi/pi-coding-agent";

export function registerEnvoyWhoamiCommand(
  api: Pick<PiApi, "registerCommand">,
  replyAddress: (context: CommandContext, liveSessionID: string) => Promise<string>
): void {
  api.registerCommand("whoami", {
    description: "Copy session ID",
    handler: async (_args, context: CommandContext) => {
      const sessionID = await replyAddress(context, context.sessionManager.getSessionId());
      if (sessionID === "") {
        context.ui.notify("No active session", "warning");
        return;
      }
      const copied = await copySessionID(copyToClipboard, sessionID);
      context.ui.notify(
        copied ? `Session ID copied: ${sessionID}` : `Could not copy session ID: ${sessionID}`,
        copied ? "info" : "warning"
      );
    },
  });
}

async function copySessionID(
  copyToClipboard: (text: string) => Promise<void>,
  sessionID: string
): Promise<boolean> {
  try {
    await copyToClipboard(sessionID);
    return true;
  } catch {
    return false;
  }
}
