import { readFileSync } from "node:fs";
import { type DpopKey, importDpopKey } from "@legion/cipher-client/dpop";
import { readErrorCode } from "@legion/cipher-client/error-text";
import { holdSecret } from "@legion/contracts/held-secrets";
import type { RequestCredential } from "./bearer";
import { httpUrl } from "./envoy-config";
import { sendable } from "./secret-file";

export const TOKEN_FILE_VAR = "DISPATCH_BROKER_TOKEN_FILE";
export const DPOP_KEY_FILE_VAR = "DISPATCH_BROKER_DPOP_KEY_FILE";

export interface TokenFiles {
  readonly tokenFile: string;
  readonly keyFile: string;
}

const PKCS8_LABEL = "PRIVATE KEY";

const PKCS8_PEM = new RegExp(
  `^-----BEGIN ${PKCS8_LABEL}-----\\r?\\n(?:[A-Za-z0-9+/=]+\\r?\\n)+-----END ${PKCS8_LABEL}-----$`
);

function readNamed(variable: string, filePath: string): string {
  try {
    return readFileSync(filePath, "utf8");
  } catch (error) {
    throw new Error(
      `${variable} names ${filePath}, which could not be read (${readErrorCode(error)})`
    );
  }
}

export function tokenIn(filePath: string): string {
  const token = readNamed(TOKEN_FILE_VAR, filePath).trim();
  if (token === "") {
    throw new Error(
      `${TOKEN_FILE_VAR} names ${filePath}, which holds no token: it is empty or blank`
    );
  }
  if (!sendable(token)) {
    throw new Error(
      `${TOKEN_FILE_VAR} names ${filePath}, which holds whitespace or a control character inside its token`
    );
  }
  return holdSecret(token);
}

export async function keyIn(filePath: string, now?: () => number): Promise<DpopKey> {
  const pem = readNamed(DPOP_KEY_FILE_VAR, filePath).trim();
  if (!PKCS8_PEM.test(pem)) {
    throw new Error(
      `${DPOP_KEY_FILE_VAR} names ${filePath}, which does not hold one P-256 private key in PKCS#8 PEM`
    );
  }
  return await importDpopKey(pem, `${DPOP_KEY_FILE_VAR}'s key ${filePath}`, now);
}

export function fileTokenCredential(
  files: TokenFiles,
  dispatchUrl: string,
  proofOrigin?: string
): RequestCredential {
  const origin = httpUrl(dispatchUrl)?.origin;
  let presented = "";
  return {
    scheme: "DPoP",
    async headers(method: string, url: string): Promise<Readonly<Record<string, string>>> {
      const target = httpUrl(url);
      if (origin === undefined || target?.origin !== origin) {
        throw new Error(
          `the token ${TOKEN_FILE_VAR} names goes to DISPATCH_URL's origin (${origin}) alone, and this request is for ${target?.origin ?? "a URL that is not http or https"}`
        );
      }
      const proofUrl = proofOrigin === undefined ? url : `${proofOrigin}${target.pathname}`;
      const token = tokenIn(files.tokenFile);
      const key = await keyIn(files.keyFile);
      presented = token;
      return {
        Authorization: `DPoP ${token}`,
        DPoP: await key.proof({ method, url: proofUrl, accessToken: token }),
      };
    },
    stale(): void {},
    secret: () => presented,
  };
}
