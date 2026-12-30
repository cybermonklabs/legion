import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm, stat, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { DispatchSignInScope } from "@legion/contracts";
import { withDeviceLoginLock } from "../device-login";
import { readDeviceLogin, saveDeviceLogin } from "../device-login-file";

type LoginFields = {
  readonly credential_id: string;
  readonly refresh_token: string;
  readonly expires_at: string;
  readonly broker: string;
  readonly dispatch_scopes?: readonly DispatchSignInScope[];
  readonly access_token?: string;
  readonly access_expires_at?: string;
  readonly access_life_seconds?: number;
};

type Case = { readonly name: string; readonly text: string } & (
  | { readonly want: LoginFields; readonly saved: string; readonly error?: never }
  | { readonly error: string; readonly want?: never; readonly saved?: never }
);

const corpus = new URL(
  "../../../envoy/internal/cipherclient/testdata/device-login-files.json",
  import.meta.url
);
const cases = (await Bun.file(corpus).json()) as readonly Case[];
if (cases.length === 0) throw new Error("The device login file corpus has no cases");

for (const row of cases) {
  test(`device login bytes: ${row.name}`, async () => {
    const dir = await mkdtemp(join(tmpdir(), "device-login-file-corpus-"));
    const path = join(dir, "device-login.json");
    try {
      await writeFile(path, row.text, { mode: 0o600 });
      if (row.error !== undefined) {
        const refusal = await readDeviceLogin(path).then(
          () => "",
          (error: unknown) => (error instanceof Error ? error.message : "")
        );
        expect(refusal.startsWith(row.error), "reader refused for the corpus reason").toBe(true);
        return;
      }

      const login = await readDeviceLogin(path);
      expect(login.credentialId).toBe(row.want.credential_id);
      expect(login.refreshToken === row.want.refresh_token, "refresh token matches").toBe(true);
      expect(login.expiresAt.toISOString()).toBe(row.want.expires_at);
      expect(login.broker).toBe(row.want.broker);
      expect(login.dispatchScopes).toEqual(row.want.dispatch_scopes ?? null);
      expect(login.accessToken === (row.want.access_token ?? ""), "access token matches").toBe(
        true
      );
      expect(login.accessExpiresAt?.toISOString()).toBe(row.want.access_expires_at);
      expect(login.accessLifeSeconds).toBe(row.want.access_life_seconds ?? null);

      await withDeviceLoginLock(path, async (held) => await saveDeviceLogin(path, login, held));
      expect((await readFile(path, "utf8")) === row.saved, "writer emitted the corpus bytes").toBe(
        true
      );
      expect((await stat(path)).mode & 0o777).toBe(0o600);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
}
