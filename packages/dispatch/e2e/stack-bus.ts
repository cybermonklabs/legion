import {
  type AgentStreamHistoryPage,
  type AgentStreamImagePiece,
  type AgentStreamReplay,
  agentStreamControlSubject,
} from "@legion/contracts";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";

import { stackValue } from "./harness-ports";

export async function stackBusConnection(): Promise<NatsConnection> {
  const url = stackValue(process.env, "DISPATCH_E2E_NATS_URLS") ?? "";
  if (url === "") {
    throw new Error(
      "the stack carries no DISPATCH_E2E_NATS_URLS: a stack of two servers has a bus " +
        "(DISPATCH_E2E_PROCESSES=2), and so has the stack of a bus project"
    );
  }
  return connect({ servers: url });
}

interface AgentStreamAnswers {
  readonly replay: AgentStreamReplay;
  readonly history: Readonly<Record<string, AgentStreamHistoryPage | AgentStreamImagePiece>>;
}

export async function answerAgentStream(
  sessionID: string,
  answers: AgentStreamAnswers
): Promise<() => Promise<void>> {
  const connection = await stackBusConnection();
  connection.subscribe(agentStreamControlSubject(sessionID), {
    callback: (error, request) => {
      if (error) throw error;
      const { before = "", type } = request.json<{ before?: string; type: string }>();
      const answer = type === "replay" ? answers.replay : answers.history[before];
      if (answer !== undefined) request.respond(JSON.stringify(answer));
    },
  });
  await connection.flush();
  return () => connection.close();
}
