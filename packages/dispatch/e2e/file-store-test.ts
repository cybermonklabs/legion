import { test as browserTest } from "./test";

export const test = browserTest.extend({ fileStore: true });
