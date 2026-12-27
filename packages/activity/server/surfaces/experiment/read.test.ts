import { describe, expect, test } from "bun:test";
import { deliveredKind } from "./read";

describe("a merged pull request's delivered kind", () => {
  test("a title that proves something is a proof, even when it also links", () => {
    expect(deliveredKind("VLX-6616: Prove live memcmp after DR7 restoration")).toBe("proof");
    expect(deliveredKind("VLX-6622: prove dirty-counter returns for both PCE callers")).toBe(
      "proof"
    );
    expect(deliveredKind("VLX-6571: Prove and link CPU detection")).toBe("proof");
    expect(deliveredKind("Proves the swap dispatcher")).toBe("proof");
  });

  test("a title that links and proves nothing is a link", () => {
    expect(deliveredKind("VLX-6621: Link the CR4.PCE update through the native writer")).toBe(
      "link"
    );
    expect(deliveredKind("VLX-6585: Preserve DF in CPU signature and platform links")).toBe("link");
  });

  test("a word that only contains prove or link is another change", () => {
    expect(deliveredKind("Improve the memblock region filter")).toBe("other");
    expect(deliveredKind("Approve the linker script")).toBe("other");
    expect(deliveredKind("VLX-6614: Preserve DF in the memblock region filter")).toBe("other");
  });

  test("a pull request with no title is another change", () => {
    expect(deliveredKind(null)).toBe("other");
  });
});
