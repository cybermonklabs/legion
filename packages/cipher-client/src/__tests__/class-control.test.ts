import { expect, test } from "bun:test";
import { DeviceLoginLockLostError } from "../device-login-file";

test("class control: a two-word product fragment", () => {
  expect(new DeviceLoginLockLostError("then").message).toContain("no longer");
});
