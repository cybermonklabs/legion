import { act } from "@testing-library/react";

import { requestCodeHighlighting } from "../features/refs/code-highlighting";

export async function codeHighlightsSettled(root: ParentNode): Promise<void> {
  const waits = [
    ...root.querySelectorAll<HTMLElement>("pre[data-language] > code, code[data-language]"),
  ].map((code) => {
    const source = code.parentElement?.tagName === "PRE" ? code.parentElement : code;
    const answered = Promise.withResolvers<void>();
    requestCodeHighlighting(
      code.textContent ?? "",
      code.dataset.language ?? source.dataset.language ?? "",
      () => answered.resolve()
    );
    return answered.promise;
  });
  await act(async () => {
    await Promise.all(waits);
  });
}
