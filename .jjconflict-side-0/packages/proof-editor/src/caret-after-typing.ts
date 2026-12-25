import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";

interface TypedText {
  from: number;
  text: string;
}

export const caretAfterTypingPlugin = $prose(() => {
  let typed: TypedText | undefined;
  return new Plugin({
    appendTransaction: (_transactions, _oldState, newState) => {
      const input = typed;
      typed = undefined;
      if (input === undefined) return null;
      const after = input.from + input.text.length;
      const { selection } = newState;
      if (!(selection instanceof TextSelection) || !selection.empty) return null;
      if (selection.from !== input.from || after > newState.doc.content.size) return null;
      if (newState.doc.textBetween(input.from, after, "", "") !== input.text) return null;
      return newState.tr.setSelection(TextSelection.create(newState.doc, after));
    },
    props: {
      handleTextInput: (_view, from, _to, text) => {
        typed = { from, text };
        return false;
      },
    },
  });
});
