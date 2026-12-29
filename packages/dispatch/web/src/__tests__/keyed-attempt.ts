import { expect } from "bun:test";

export const keyedAttempt = expect.objectContaining({ key: expect.any(String) });
