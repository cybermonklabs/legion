import { createHash } from "node:crypto";
// SOCKET=lost drops the live connection, which raises the "Reconnecting…" pill; otherwise it opens and stays quiet, as for a person who is signed in.
export const subscribed = [];
const sockets = new Set();
export const sayEvent = (id, event) => { const sub = subscribed.filter((one) => one.type === "subscribe" && one.view?.kind === "events").at(-1)?.sub; for (const one of sockets) one.write(frameOf({ event, id, sub, type: "event" })); return sub; };
export const dropAll = () => { for (const one of sockets) one.destroy(); sockets.clear(); };
const frameOf = (value) => { const body = Buffer.from(JSON.stringify(value)); return Buffer.concat([body.length < 126 ? Buffer.from([0x81, body.length]) : Buffer.from([0x81, 126, body.length >> 8, body.length & 255]), body]); };
export const live = (server) => server.on("upgrade", (ask, socket) => {
  socket.on("error", () => {});
  if (process.env.SOCKET === "lost") return socket.destroy();
  const accept = createHash("sha1").update(`${ask.headers["sec-websocket-key"]}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`).digest("base64");
  socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`);
  if (process.env.BEAT !== "0") { const beat = setInterval(() => { if (!socket.destroyed) socket.write(frameOf({ type: "heartbeat" })); }, 10_000); socket.on("close", () => clearInterval(beat)); }
  if (process.env.DROP_AT) setTimeout(() => socket.destroy(), Number(process.env.DROP_AT) * 1000).unref();
  sockets.add(socket); socket.on("close", () => sockets.delete(socket));
  let held = Buffer.alloc(0);
  socket.on("data", (more) => {
    held = Buffer.concat([held, more]);
    while (held.length >= 6) {
      const op = held[0] & 15;
      let size = held[1] & 127;
      let at = 2;
      if (size === 126) { size = held.readUInt16BE(2); at = 4; }
      if (held.length < at + 4 + size) return;
      const mask = held.subarray(at, at + 4);
      const text = Buffer.from(held.subarray(at + 4, at + 4 + size).map((byte, i) => byte ^ mask[i % 4])).toString();
      held = held.subarray(at + 4 + size);
      if (op === 8) return socket.end();
      if (op !== 1) continue;
      const said = JSON.parse(text);
      subscribed.push(said);
      if (said.type === "subscribe" && said.view?.kind === "events") socket.write(frameOf({ replay_complete: true, since: said.resume?.since ?? "0", sub: said.sub, type: "events_start" }));
    }
  });
});
