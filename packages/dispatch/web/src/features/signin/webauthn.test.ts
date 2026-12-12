import { afterEach, beforeEach, expect, type Mock, mock, test } from "bun:test";

import createFixture from "../../../../../contracts/fixtures/chromium-passkey-create.json";
import getFixture from "../../../../../contracts/fixtures/chromium-passkey-get.json";
import { makePasskey, signWithPasskey } from "./webauthn";

let create: Mock<(options: CredentialCreationOptions) => Promise<Credential | null>>;
let get: Mock<(options: CredentialRequestOptions) => Promise<Credential | null>>;
let originalCredentials: PropertyDescriptor | undefined;

beforeEach(() => {
  originalCredentials = Object.getOwnPropertyDescriptor(navigator, "credentials");
  create = mock(async (_options: CredentialCreationOptions): Promise<Credential | null> => null);
  get = mock(async (_options: CredentialRequestOptions): Promise<Credential | null> => null);
  Object.defineProperty(navigator, "credentials", { configurable: true, value: { create, get } });
});

afterEach(() => {
  if (originalCredentials === undefined) Reflect.deleteProperty(navigator, "credentials");
  else Object.defineProperty(navigator, "credentials", originalCredentials);
});

function bytes(base64url: string): ArrayBuffer {
  return Uint8Array.from(Buffer.from(base64url, "base64url")).buffer;
}

/** Rebuild the browser's buffers and methods from its captured JSON. There is no toJSON method
 *  here: the adapter must also work in browsers that expose WebAuthn but not that newer method. */
function credential(
  answer: typeof createFixture.answer | typeof getFixture.answer,
  response: Record<string, unknown>
): Credential {
  return {
    authenticatorAttachment: answer.authenticatorAttachment,
    getClientExtensionResults: () => structuredClone(answer.clientExtensionResults),
    id: answer.id,
    rawId: bytes(answer.rawId),
    response,
    type: answer.type,
  } as unknown as Credential;
}

test("Chromium's creation options become browser buffers and its answer round-trips exactly", async () => {
  const { options, answer } = structuredClone(createFixture);
  const response = answer.response;
  create.mockResolvedValueOnce(
    credential(answer, {
      attestationObject: bytes(response.attestationObject),
      clientDataJSON: bytes(response.clientDataJSON),
      getAuthenticatorData: () => bytes(response.authenticatorData),
      getPublicKey: () => bytes(response.publicKey),
      getPublicKeyAlgorithm: () => response.publicKeyAlgorithm,
      getTransports: () => [...response.transports],
    })
  );

  const body = await makePasskey(options as Parameters<typeof makePasskey>[0]);

  expect(create).toHaveBeenCalledTimes(1);
  const asked = create.mock.calls[0]?.[0].publicKey;
  if (asked === undefined) throw new Error("navigator.credentials.create was asked nothing");
  expect(new Uint8Array(asked.challenge as ArrayBuffer)).toEqual(
    new Uint8Array(bytes(options.publicKey.challenge))
  );
  expect(new Uint8Array(asked.user.id as ArrayBuffer)).toEqual(
    new Uint8Array(bytes(options.publicKey.user.id))
  );
  expect<unknown>(asked).toEqual({
    ...options.publicKey,
    challenge: bytes(options.publicKey.challenge),
    user: { ...options.publicKey.user, id: bytes(options.publicKey.user.id) },
  });
  expect<unknown>(body).toEqual(answer);
  expect(get).not.toHaveBeenCalled();
});

test("Chromium's discoverable request becomes browser buffers and its answer round-trips exactly", async () => {
  const { options, answer } = structuredClone(getFixture);
  const response = answer.response;
  get.mockResolvedValueOnce(
    credential(answer, {
      authenticatorData: bytes(response.authenticatorData),
      clientDataJSON: bytes(response.clientDataJSON),
      signature: bytes(response.signature),
      userHandle: bytes(response.userHandle),
    })
  );

  const body = await signWithPasskey(options as Parameters<typeof signWithPasskey>[0]);

  expect(get).toHaveBeenCalledTimes(1);
  const asked = get.mock.calls[0]?.[0].publicKey;
  if (asked === undefined) throw new Error("navigator.credentials.get was asked nothing");
  expect(new Uint8Array(asked.challenge as ArrayBuffer)).toEqual(
    new Uint8Array(bytes(options.publicKey.challenge))
  );
  expect<unknown>(asked).toEqual({
    ...options.publicKey,
    challenge: bytes(options.publicKey.challenge),
  });
  expect(asked.allowCredentials).toBeUndefined();
  expect<unknown>(body).toEqual(answer);
  expect(create).not.toHaveBeenCalled();
});
