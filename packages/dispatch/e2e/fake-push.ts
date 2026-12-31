export interface FakePushSubscription {
  readonly endpoint: string;
  readonly keys: { readonly p256dh: string; readonly auth: string };
}

export interface PushPlaintext {
  readonly web_push: 8030;
  readonly mutable: boolean;
  readonly notification: {
    readonly title: "Dispatch";
    readonly body: "Open Dispatch to see what needs your attention.";
    readonly tag: "dispatch-push";
    readonly navigate: string;
    readonly data: {
      readonly title: string;
      readonly body: string;
      readonly ask_id: string;
      readonly recipient_login: string;
      readonly waiting: string[];
      readonly complete: boolean;
      readonly as_of: string;
      readonly navigate: string;
    };
  };
}

export interface FakePush {
  readonly plaintext: PushPlaintext;
  readonly endpoint: string;
}

interface Receiver {
  readonly privateKey: CryptoKey;
  readonly publicKey: Uint8Array<ArrayBuffer>;
  readonly auth: Uint8Array<ArrayBuffer>;
}

const receivers = new Map<string, Receiver>();
const requests: FakePush[] = [];
const encoder = new TextEncoder();
const decoder = new TextDecoder("utf-8", { fatal: true });
const keyAgreement = { name: "ECDH", namedCurve: "P-256" } as const;

async function hkdf(
  ikm: BufferSource,
  salt: BufferSource,
  info: BufferSource,
  length: number
): Promise<ArrayBuffer> {
  return crypto.subtle.deriveBits(
    { name: "HKDF", hash: "SHA-256", salt, info },
    await crypto.subtle.importKey("raw", ikm, "HKDF", false, ["deriveBits"]),
    length * 8
  );
}

async function decrypt(body: ArrayBuffer, receiver: Receiver): Promise<PushPlaintext> {
  const bytes = new Uint8Array(body);
  const size = new DataView(body).getUint32(16);
  const senderLength = bytes[20];
  const headerLength = 21 + senderLength;
  if (
    senderLength !== 65 ||
    bytes.length - headerLength <= 16 ||
    bytes.length - headerLength > size
  ) {
    throw new Error("Expected one aes128gcm record with an uncompressed sender key");
  }
  const senderBytes = bytes.subarray(21, headerLength);
  const sender = await crypto.subtle.importKey("raw", senderBytes, keyAgreement, false, []);
  const secret = await crypto.subtle.deriveBits(
    { name: "ECDH", public: sender },
    receiver.privateKey,
    256
  );
  const info = new Uint8Array([
    ...encoder.encode("WebPush: info\0"),
    ...receiver.publicKey,
    ...senderBytes,
  ]);
  const material = await hkdf(secret, receiver.auth, info, 32);
  const salt = bytes.subarray(0, 16);
  const cek = await hkdf(material, salt, encoder.encode("Content-Encoding: aes128gcm\0"), 16);
  const nonce = await hkdf(material, salt, encoder.encode("Content-Encoding: nonce\0"), 12);
  const key = await crypto.subtle.importKey("raw", cek, "AES-GCM", false, ["decrypt"]);
  const plaintext = new Uint8Array(
    await crypto.subtle.decrypt({ name: "AES-GCM", iv: nonce }, key, bytes.subarray(headerLength))
  );
  let end = plaintext.length - 1;
  while (plaintext[end] === 0) end -= 1;
  if (plaintext[end] !== 2) throw new Error("Missing final aes128gcm record delimiter");
  return JSON.parse(decoder.decode(plaintext.subarray(0, end)));
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    const url = new URL(request.url);
    if (url.pathname === "/__fixture/requests" && request.method === "GET") {
      return Response.json(requests);
    }
    if (url.pathname === "/__fixture/subscriptions" && request.method === "POST") {
      const { privateKey, publicKey: key } = await crypto.subtle.generateKey(keyAgreement, false, [
        "deriveBits",
      ]);
      const publicKey = new Uint8Array(await crypto.subtle.exportKey("raw", key));
      const auth = crypto.getRandomValues(new Uint8Array(16));
      const path = `/push/${crypto.randomUUID()}`;
      receivers.set(path, { privateKey, publicKey, auth });
      const options = { alphabet: "base64url", omitPadding: true } as const;
      const subscription: FakePushSubscription = {
        endpoint: new URL(path, url).href,
        keys: { p256dh: publicKey.toBase64(options), auth: auth.toBase64(options) },
      };
      return Response.json(subscription, { status: 201 });
    }
    const receiver = receivers.get(url.pathname);
    if (receiver === undefined || request.method !== "POST") {
      return new Response(null, { status: 404 });
    }
    if (request.headers.get("content-encoding") !== "aes128gcm") {
      return new Response("Expected aes128gcm content encoding", { status: 400 });
    }
    try {
      const plaintext = await decrypt(await request.arrayBuffer(), receiver);
      requests.push({ plaintext, endpoint: url.href });
      return new Response(null, { status: 201 });
    } catch (error) {
      console.error("Push fixture could not decrypt the delivery:", error);
      return new Response("Invalid encrypted Web Push", { status: 400 });
    }
  },
});

console.log(`fake push listening on 127.0.0.1:${server.port}`);
