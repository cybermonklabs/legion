import { expect, test } from "bun:test";
import { withMarksEditor } from "./marks-editor";
import { pastePlainText, withHTMLElementGlobal } from "./paste";

test("a refused paste leaves the next paste's text intact instead of poisoning every later one", async () => {
  await withMarksEditor("", async ({ view }) => {
    expect(() => pastePlainText(view, 'see <span data-dispatch="bogus">this</span> now')).toThrow();

    const table =
      '| a | b |\n| --- | --- |\n| **bold** | <span data-dispatch="ask" data-id="a1" data-by="human:alice">q</span> |\n';
    expect(() => withHTMLElementGlobal(() => pastePlainText(view, table))).not.toThrow();
    expect(view.state.doc.textContent).toContain("q");
    expect(view.state.doc.textContent).toContain("bold");
    const types: string[] = [];
    let sawTable = false;
    view.state.doc.descendants((node) => {
      if (node.type.name === "table") sawTable = true;
      for (const mark of node.marks) types.push(mark.type.name);
      return true;
    });
    expect(sawTable).toBe(true);
    expect(types).toContain("strong");
    expect(types).toContain("dispatchAsk");

    expect(() => pastePlainText(view, "and another")).not.toThrow();
    expect(view.state.doc.textContent).toContain("and another");
  });
});
