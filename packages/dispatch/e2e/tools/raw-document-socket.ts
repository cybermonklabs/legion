import type { IncomingMessage } from "node:http";
import { createRequire } from "node:module";
import { MessageType } from "@legion/proof-editor/sync-wire";
import {
  createEncoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";
import { isUpdateVersion } from "../acceptance/production-read-evidence";
import { documentFrame, SYNC_UPDATE } from "../document-frames";

export interface RawSocketEvidence {
  readonly status: number;
  readonly scope?: "readonly" | "read-write";
  readonly sent: boolean;
  readonly code?: "EARLIER_PAGE_REFUSED";
  readonly closeCode?: number;
  readonly receipt?: number;
  readonly writeReceipts: string[];
}

interface WireSocket {
  binaryType: "arraybuffer";
  on(event: "open" | "error", listener: () => void): void;
  on(event: "close", listener: (code: number) => void): void;
  on(event: "message", listener: (data: ArrayBuffer) => void): void;
  on(
    event: "unexpected-response",
    listener: (_request: unknown, response: IncomingMessage) => void
  ): void;
  send(data: Uint8Array): void;
  terminate(): void;
}

const timeout = 15_000;
export const updateReceiptsHeader = "Dispatch-Update-Receipts";
export const updateReceiptHeader = "Dispatch-Update-Receipt";
const storedUpdatePrefix = "dispatch-stored-update:";

export function versionReceipt(message: string | undefined): string | undefined {
  if (!message?.startsWith(storedUpdatePrefix)) return undefined;
  const version = message.slice(storedUpdatePrefix.length);
  return isUpdateVersion(version) ? version : undefined;
}

export async function rawDocumentSocket(
  origin: string,
  bearer: string,
  address: URL,
  artifactId: string,
  update: Uint8Array
): Promise<RawSocketEvidence> {
  const httpOrigin = new URL(origin);
  const protocol = httpOrigin.protocol === "https:" ? "wss:" : "ws:";
  const schema = address.searchParams.get("schema_version");
  if (
    address.protocol !== protocol ||
    address.host !== httpOrigin.host ||
    address.username !== "" ||
    address.password !== "" ||
    address.pathname !== `/ws/doc/${artifactId}` ||
    schema === null
  ) {
    throw new Error(
      "Document socket address does not name the selected Dispatch document and schema"
    );
  }
  const Socket = createRequire(import.meta.url)("ws") as new (
    url: string,
    options: { followRedirects: false; headers: Record<string, string> }
  ) => WireSocket;
  const socket = new Socket(address.href, {
    followRedirects: false,
    headers: {
      Authorization: `Bearer ${bearer}`,
      Origin: origin,
      [updateReceiptsHeader]: "1",
    },
  });
  const result = Promise.withResolvers<RawSocketEvidence>();
  let status = 0;
  let sent = false;
  let scope: RawSocketEvidence["scope"];
  const writeReceipts: string[] = [];
  const evidence = (more: Partial<RawSocketEvidence> = {}): RawSocketEvidence => ({
    status,
    sent,
    writeReceipts,
    ...(scope === undefined ? {} : { scope }),
    ...more,
  });
  const frame = (type: MessageType, subtype: number) => {
    const encoder = createEncoder();
    writeVarString(encoder, artifactId);
    writeVarUint(encoder, type);
    writeVarUint(encoder, subtype);
    return encoder;
  };
  const timer = setTimeout(() => result.resolve(evidence()), timeout);
  socket.binaryType = "arraybuffer";
  socket.on("unexpected-response", (_request, response) => {
    status = response.statusCode ?? 0;
    let prefix = "";
    response.setEncoding("utf8");
    response.on("data", (data: string) => {
      prefix = (prefix + data).slice(0, 32);
    });
    response.on("end", () =>
      result.resolve(
        evidence(
          status === 409 && prefix.startsWith("EARLIER_PAGE_REFUSED:")
            ? { code: "EARLIER_PAGE_REFUSED" }
            : {}
        )
      )
    );
    response.on("error", () => result.resolve(evidence()));
  });
  socket.on("open", () => {
    status = 101;
    const auth = frame(MessageType.Auth, 0);
    writeVarString(auth, schema);
    try {
      socket.send(toUint8Array(auth));
    } catch {
      return;
    }
  });
  socket.on("message", (data) => {
    const answer = documentFrame(Buffer.from(data), "server", 0, 0);
    if (answer.document !== artifactId) return;
    const version = versionReceipt(answer.stateless);
    if (sent && version !== undefined) writeReceipts.push(version);
    if (answer.auth?.kind === 1) result.resolve(evidence());
    if (answer.auth?.kind === 2 && !sent) {
      if (answer.auth.scope === "readonly") {
        scope = "readonly";
        result.resolve(evidence());
      } else if (answer.auth.scope === "read-write") {
        scope = "read-write";
        const delta = frame(MessageType.Sync, SYNC_UPDATE);
        writeVarUint8Array(delta, update);
        try {
          socket.send(toUint8Array(delta));
          sent = true;
        } catch {
          result.resolve(evidence());
        }
      }
    }
    if (sent && answer.status !== undefined) result.resolve(evidence({ receipt: answer.status }));
  });
  socket.on("close", (closeCode) => result.resolve(evidence({ closeCode })));
  socket.on("error", () => result.resolve(evidence()));
  try {
    return await result.promise;
  } finally {
    clearTimeout(timer);
    socket.terminate();
  }
}
