import { type Mock, spyOn } from "bun:test";

import { api } from "../api/client";
import { resetKnownSessions } from "../features/refs/known-sessions";

export function stubKnownSessions(
  answer: typeof api.getKnownSessions = async () => ({ sessions: [] })
): Mock<typeof api.getKnownSessions> {
  const stub = spyOn(api, "getKnownSessions").mockImplementation(answer);
  const restore = stub.mockRestore.bind(stub);
  return Object.defineProperty(stub, "mockRestore", {
    configurable: true,
    value: () => {
      resetKnownSessions();
      restore();
    },
  });
}
