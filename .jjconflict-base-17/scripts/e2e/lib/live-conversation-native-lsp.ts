import { nativeMarkers } from "./live-conversation-native-inputs";
import { fields } from "./live-conversation-runtime";

let input = Buffer.alloc(0);
function send(packet: object) {
  const body = JSON.stringify({ jsonrpc: "2.0", ...packet });
  process.stdout.write(`Content-Length: ${Buffer.byteLength(body)}\r\n\r\n${body}`);
}

process.stdin.on("data", (chunk: Buffer) => {
  input = Buffer.concat([input, chunk]);
  for (;;) {
    const headerEnd = input.indexOf("\r\n\r\n");
    if (headerEnd < 0) return;
    const length = Number(
      /Content-Length: (\d+)/i.exec(input.subarray(0, headerEnd).toString())?.[1]
    );
    if (!Number.isSafeInteger(length)) throw new Error("Invalid LSP fixture packet length");
    const start = headerEnd + 4;
    if (input.length < start + length) return;
    const { id, method, params } = fields(
      JSON.parse(input.subarray(start, start + length).toString())
    );
    input = input.subarray(start + length);
    if (method === "initialize") {
      send({ id, result: { capabilities: { textDocumentSync: 1 } } });
    } else if (method === "textDocument/didOpen" || method === "textDocument/didChange") {
      send({
        method: "textDocument/publishDiagnostics",
        params: {
          uri: fields(fields(params).textDocument).uri,
          diagnostics: [
            {
              range: { start: { line: 0, character: 0 }, end: { line: 0, character: 1 } },
              severity: 1,
              source: "native fixture",
              message: nativeMarkers.diagnostic,
            },
          ],
        },
      });
    } else if (id !== undefined) {
      send({ id, result: null });
    } else if (method === "exit") {
      process.exit(0);
    }
  }
});
