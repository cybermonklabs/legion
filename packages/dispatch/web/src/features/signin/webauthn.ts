import type {
  PasskeyAssertion,
  PasskeyCreationOptions,
  PasskeyCredentialDescriptor,
  PasskeyRegistration,
  PasskeyRequestOptions,
} from "@legion/contracts";

/** Decode the server's unpadded base64url buffers for the browser's WebAuthn methods. */
function bytes(text: string): ArrayBuffer {
  const base64 = text.replaceAll("-", "+").replaceAll("_", "/");
  const binary = atob(base64.padEnd(base64.length + ((4 - (base64.length % 4)) % 4), "="));
  return Uint8Array.from(binary, (byte) => byte.charCodeAt(0)).buffer;
}

/** Encode a browser buffer as WebAuthn's unpadded base64url JSON. */
function base64url(buffer: ArrayBuffer): string {
  let binary = "";
  for (const byte of new Uint8Array(buffer)) binary += String.fromCharCode(byte);
  return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

function descriptors(
  list: readonly PasskeyCredentialDescriptor[]
): PublicKeyCredentialDescriptor[] {
  return list.map(({ id, transports, type }) => ({
    id: bytes(id),
    type,
    ...(transports === undefined
      ? {}
      : { transports: [...transports] as AuthenticatorTransport[] }),
  }));
}

/** Common credential fields, including extensions, without depending on the newer toJSON API. */
function credentialJSON(credential: PublicKeyCredential) {
  return {
    ...(credential.authenticatorAttachment == null
      ? {}
      : { authenticatorAttachment: credential.authenticatorAttachment }),
    clientExtensionResults: { ...credential.getClientExtensionResults() },
    id: credential.id,
    rawId: base64url(credential.rawId),
    type: "public-key" as const,
  };
}

/** Create a passkey from the begin's options, retaining every standard registration response field. */
export async function makePasskey({
  publicKey,
}: PasskeyCreationOptions): Promise<PasskeyRegistration> {
  const made = await navigator.credentials.create({
    publicKey: {
      ...publicKey,
      challenge: bytes(publicKey.challenge),
      rp: { ...publicKey.rp },
      user: { ...publicKey.user, id: bytes(publicKey.user.id) },
      pubKeyCredParams: publicKey.pubKeyCredParams.map((parameter) => ({ ...parameter })),
      ...(publicKey.excludeCredentials === undefined
        ? {}
        : { excludeCredentials: descriptors(publicKey.excludeCredentials) }),
    } as PublicKeyCredentialCreationOptions,
  });
  if (made === null) throw new DOMException("No passkey was made", "NotAllowedError");
  const credential = made as PublicKeyCredential;
  const response = credential.response as AuthenticatorAttestationResponse;
  const publicKeyBytes = response.getPublicKey?.();
  return {
    ...credentialJSON(credential),
    response: {
      attestationObject: base64url(response.attestationObject),
      clientDataJSON: base64url(response.clientDataJSON),
      ...(typeof response.getAuthenticatorData === "function"
        ? { authenticatorData: base64url(response.getAuthenticatorData()) }
        : {}),
      ...(publicKeyBytes == null ? {} : { publicKey: base64url(publicKeyBytes) }),
      ...(typeof response.getPublicKeyAlgorithm === "function"
        ? { publicKeyAlgorithm: response.getPublicKeyAlgorithm() }
        : {}),
      ...(typeof response.getTransports === "function"
        ? { transports: response.getTransports() }
        : {}),
    },
  };
}

/** Ask for a discoverable passkey and encode its assertion for the finish. */
export async function signWithPasskey({
  publicKey,
}: PasskeyRequestOptions): Promise<PasskeyAssertion> {
  const signed = await navigator.credentials.get({
    publicKey: {
      ...publicKey,
      challenge: bytes(publicKey.challenge),
      ...(publicKey.allowCredentials === undefined
        ? {}
        : { allowCredentials: descriptors(publicKey.allowCredentials) }),
    } as PublicKeyCredentialRequestOptions,
  });
  if (signed === null) throw new DOMException("No passkey was used", "NotAllowedError");
  const credential = signed as PublicKeyCredential;
  const response = credential.response as AuthenticatorAssertionResponse;
  return {
    ...credentialJSON(credential),
    response: {
      authenticatorData: base64url(response.authenticatorData),
      clientDataJSON: base64url(response.clientDataJSON),
      signature: base64url(response.signature),
      ...(response.userHandle === null ? {} : { userHandle: base64url(response.userHandle) }),
    },
  };
}

/** Whether the browser exposes the WebAuthn ceremony methods. */
export function passkeysSupported(): boolean {
  return (
    typeof window.PublicKeyCredential === "function" &&
    typeof navigator.credentials?.create === "function" &&
    typeof navigator.credentials?.get === "function"
  );
}
