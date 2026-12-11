import type { TestingLibraryMatchers } from "@testing-library/jest-dom/matchers";

// The package preload installs these matchers on Bun's expect, not Jest's or Vitest's.
declare module "bun:test" {
  interface Matchers<T> extends TestingLibraryMatchers<unknown, T> {}
  interface AsymmetricMatchers extends TestingLibraryMatchers<unknown, void> {}
}
