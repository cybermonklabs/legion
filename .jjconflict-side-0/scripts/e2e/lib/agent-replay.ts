export interface AgentReplayRead {
  readonly url: string;
  readonly sessionId: string;
  readonly emptyAfterMs: number;
  readonly timeoutMs: number;
}

export function readAgentReplay(read: AgentReplayRead): Promise<unknown> {
  const result = Promise.withResolvers<unknown>();
  const sub = "agent-replay";
  const seconds = read.timeoutMs / 1_000;
  const socket = new WebSocket(read.url);
  let responding: boolean | null = null;
  let settled = false;
  let cancelEmpty: (() => void) | undefined;
  const settle = (outcome: { readonly replay: unknown } | Error) => {
    if (settled) return;
    settled = true;
    clearTimeout(timeout);
    cancelEmpty?.();
    socket.close(1000);
    if (outcome instanceof Error) result.reject(outcome);
    else result.resolve(outcome.replay);
  };
  const timeout = setTimeout(() => {
    settle(
      new Error(
        responding === null
          ? `Dispatch sent nothing for the agent view within ${seconds}s`
          : responding
            ? `Dispatch said the session is responding and sent no replay within ${seconds}s (responding: true), so the agent view has no replay`
            : `the session did not answer Dispatch's replay request within ${seconds}s (responding: false), so the agent view has no replay`
      )
    );
  }, read.timeoutMs);

  socket.addEventListener("open", () => {
    socket.send(
      JSON.stringify({
        sub,
        type: "subscribe",
        view: { kind: "agent", session_id: read.sessionId },
      })
    );
  });
  socket.addEventListener("message", (message) => {
    let frame: unknown;
    try {
      frame = JSON.parse(String(message.data));
    } catch {
      return;
    }
    if (typeof frame !== "object" || frame === null || !("type" in frame)) return;
    if (frame.type === "error" && (!("sub" in frame) || frame.sub === sub)) {
      const code = "code" in frame ? String(frame.code) : "";
      const reason = "message" in frame ? String(frame.message) : "";
      settle(new Error(`Dispatch refused the agent view: ${code}: ${reason}`));
      return;
    }
    if (!("sub" in frame) || frame.sub !== sub) return;
    if (frame.type === "ended") {
      const reason = "reason" in frame ? String(frame.reason) : "";
      settle(new Error(`Dispatch ended the agent view before its replay (${reason})`));
      return;
    }
    if (frame.type !== "agent" || !("event" in frame) || !("data" in frame)) return;
    if (frame.event === "responder") {
      const data = frame.data;
      responding =
        typeof data === "object" &&
        data !== null &&
        "responding" in data &&
        data.responding === true;
      cancelEmpty?.();
      cancelEmpty = undefined;
      if (responding) {
        const empty = setTimeout(() => {
          settle(
            new Error(
              "the session's replay is empty: Dispatch said the session is responding and sent no replay"
            )
          );
        }, read.emptyAfterMs);
        cancelEmpty = () => clearTimeout(empty);
      }
      return;
    }
    if (frame.event === "replay") settle({ replay: frame.data });
  });
  socket.addEventListener("close", (event) => {
    settle(
      new Error(
        `the live socket closed before the session's replay (${event.code} ${event.reason})`
      )
    );
  });
  return result.promise;
}
