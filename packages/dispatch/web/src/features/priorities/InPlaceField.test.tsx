import { expect, jest, test } from "bun:test";
import { act, render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useState } from "react";
import {
  BeforeEffects,
  type StepBeforeEffects,
  stepBeforeEffects,
} from "../../__tests__/before-effects";
import { jump, onFakeClock, realClock, settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { userOnFakeClock } from "../../__tests__/user";
import { createApiClient, priorityPatchRequest } from "../../api/client";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import type { WriteAnswer } from "./field-arrival";
import { InPlaceField, SAVE_AFTER_MS } from "./InPlaceField";

function Field({ saves = [] }: { saves?: string[] }): ReactNode {
  const [value, setValue] = useState("Old name");
  const [sent, setSent] = useState<string>();
  return (
    <>
      <InPlaceField
        label="Title"
        onSave={(next) => {
          saves.push(next);
          setSent(next);
        }}
        value={value}
      />
      <button onClick={() => setValue(sent ?? value)} type="button">
        Land the write
      </button>
      <button onClick={() => setValue("Written elsewhere")} type="button">
        Write it elsewhere
      </button>
    </>
  );
}

test("the text a reader left stands through the write, rather than the old text returning", async () => {
  const user = userEvent.setup();
  const view = render(<Field />);
  const page = within(view.container);
  const field = page.getByRole("textbox", { name: "Title" });
  await user.clear(field);
  await user.type(field, "New name");
  await user.tab();
  expect((field as HTMLInputElement).value).toBe("New name");
  expect(field).toHaveAttribute("title", "New name");
  await user.click(page.getByRole("button", { name: "Land the write" }));
  expect((field as HTMLInputElement).value).toBe("New name");
  view.unmount();
});

test("a text written elsewhere replaces what a field the reader is not holding shows", async () => {
  const user = userEvent.setup();
  const view = render(<Field />);
  const page = within(view.container);
  await user.click(page.getByRole("button", { name: "Write it elsewhere" }));
  expect((page.getByRole("textbox", { name: "Title" }) as HTMLInputElement).value).toBe(
    "Written elsewhere"
  );
  view.unmount();
});

test("a heading pasted on two lines at the end or in the middle of the old text is saved as one line, with the caret after it", async () => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const view = render(
    <InPlaceField
      closed="heading"
      label="Title"
      onSave={(text) => {
        writes.push(text);
      }}
      value="Old"
    />
  );
  const page = within(view.container);
  try {
    await user.click(page.getByRole("heading", { name: "Old" }));
    const field = page.getByRole("textbox", { name: "Title" });
    expect(document.activeElement).toBe(field);
    await user.paste(" name,\nand new");
    expect(field).toHaveValue("Old name, and new");
    (field as HTMLTextAreaElement).setSelectionRange(4, 4);
    await user.paste("A\nB");
    await user.keyboard("X ");
    expect(field).toHaveValue("Old A BX name, and new");
    await user.keyboard("{Enter}");
    expect(writes).toEqual(["Old A BX name, and new"]);
  } finally {
    view.unmount();
  }
});

test.each([
  ["Title", "heading"],
  ["Owner", "chip"],
] as const)("%s hands the focus on at its press", async (label, closed) => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const view = render(
    <InPlaceField
      closed={closed}
      label={label}
      onSave={(text) => {
        writes.push(text);
      }}
      value="Old"
    />
  );
  const page = within(view.container);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    if (closed === "heading") {
      act(() => page.getByRole("heading", { name: "Old" }).focus());
    } else {
      act(() => page.getByRole("button", { name: "Owner Old" }).focus());
      await user.keyboard("{Enter}");
    }
    const field = page.getByRole("textbox", { name: label });
    expect(document.activeElement).toBe(field);
    await user.keyboard(" updated{Enter}");
    expect(field).not.toBeInTheDocument();
    expect(document.activeElement).toBe(
      closed === "heading"
        ? page.getByRole("heading", { name: "Old updated" })
        : page.getByRole("button", { name: "Owner Old updated" })
    );
    expect(writes).toEqual(["Old updated"]);
  } finally {
    stopFixup();
    view.unmount();
  }
});

test("an Enter still held when a closed owner takes the focus does not open its box", () => {
  const view = render(<InPlaceField closed="chip" label="Owner" onSave={() => {}} value="Old" />);
  try {
    const owner = within(view.container).getByRole("button", { name: "Owner Old" });
    act(() => owner.focus());
    const opens = (repeat: boolean) =>
      owner.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter", repeat })
      );
    expect(opens(true)).toBe(false);
    expect(opens(false)).toBe(true);
  } finally {
    view.unmount();
  }
});

test.each([
  ["Use my text", "Use my text", ["Mine"], ["Mine"]],
  ["Use this text", "Use this text", ["Mine", "Earlier mine"], ["Earlier mine"]],
  ["Keep their text", "Keep their text", ["Mine"], []],
  ["Keep their text, below several texts,", "Keep their text", ["Mine", "Earlier mine"], []],
] as const)("%s hands the focus on at its press", async (_choice, name, initialKept, expected) => {
  const user = userEvent.setup();
  const writes: string[] = [];
  function Page() {
    const [kept, setKept] = useState<readonly string[]>(initialKept);
    return (
      <main>
        <button type="button">Back</button>
        <InPlaceField
          kept={kept}
          label="Title"
          onKeptChange={setKept}
          onSave={(text) => {
            writes.push(text);
          }}
          value="Theirs"
        />
      </main>
    );
  }
  const view = render(<Page />);
  const page = within(view.container);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const choices = page.getAllByRole("button", { name });
    act(() => choices.at(-1)?.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(page.queryByRole("alert")).not.toBeInTheDocument();
    expect(document.activeElement).toBe(page.getByRole("button", { name: "Back" }));
    expect(writes).toEqual([...expected]);
  } finally {
    stopFixup();
    view.unmount();
  }
});

test("a text written when the typing rested is not written again when the field is left", async () => {
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    const writes: string[] = [];
    const view = render(
      <InPlaceField label="Title" onSave={(next) => void writes.push(next)} value="Old name" />
    );
    const field = within(view.container).getByRole("textbox", { name: "Title" });
    await user.clear(field);
    await user.type(field, "New name");
    expect(writes).toEqual([]);
    await jump(SAVE_AFTER_MS);
    expect(writes).toEqual(["New name"]);
    await user.tab();
    expect(writes).toEqual(["New name"]);
    view.unmount();
  });
});

test("a text changed after the typing rested is written when the field is left", async () => {
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    const writes: string[] = [];
    const view = render(
      <InPlaceField label="Title" onSave={(next) => void writes.push(next)} value="Old name" />
    );
    const field = within(view.container).getByRole("textbox", { name: "Title" });
    await user.clear(field);
    await user.type(field, "New");
    await jump(SAVE_AFTER_MS);
    await user.type(field, " name");
    await user.tab();
    expect(writes).toEqual(["New", "New name"]);
    view.unmount();
  });
});

function HeldField({
  answers,
  froms,
  land,
  madeOn,
  pagehideOn,
  required,
  start = "Old name",
  step,
  writes,
}: {
  answers?: ((answer: WriteAnswer) => void)[];
  froms?: string[];
  land: { write?: (text: string) => void };
  madeOn?: string[];
  pagehideOn?: string;
  required?: boolean;
  start?: string;
  step?: StepBeforeEffects;
  writes: string[];
}): ReactNode {
  const [value, setValue] = useState(start);
  land.write = setValue;
  return (
    <>
      <InPlaceField
        label="Title"
        onSave={(next, from, on) => {
          writes.push(next);
          froms?.push(from);
          madeOn?.push(on);
          if (answers === undefined) return;
          const answer = Promise.withResolvers<WriteAnswer>();
          answers.push(answer.resolve);
          return answer.promise;
        }}
        required={required}
        value={value}
      />
      {step === undefined ? null : <BeforeEffects step={step} />}
      {pagehideOn === undefined ? null : <PagehideAfterArrival value={value} when={pagehideOn} />}
    </>
  );
}

function PagehideAfterArrival({ value, when }: { value: string; when: string }): null {
  useEffect(() => {
    if (value === when) window.dispatchEvent(new Event("pagehide"));
  }, [value, when]);
  return null;
}

function answerAt(
  answers: readonly ((answer: WriteAnswer) => void)[],
  at: number,
  answer: WriteAnswer
): Promise<void> {
  return act(async () => {
    answers[at]?.(answer);
    await settle();
  });
}

test("leaving a held field with nothing typed writes nothing, and shows what was written meanwhile", async () => {
  const user = userEvent.setup();
  const writes: string[] = [];
  const land: { write?: (text: string) => void } = {};
  const view = render(<HeldField land={land} writes={writes} />);
  const field = within(view.container).getByRole("textbox", { name: "Title" }) as HTMLInputElement;
  await user.click(field);
  act(() => land.write?.("Written elsewhere"));
  expect(document.activeElement).toBe(field);
  await user.tab();
  expect(writes).toEqual([]);
  expect(field.value).toBe("Written elsewhere");
  view.unmount();
});

function heldField(required = false) {
  const writes: string[] = [];
  const land: { write?: (text: string) => void } = {};
  const view = render(<HeldField land={land} required={required} writes={writes} />);
  const page = within(view.container);
  return {
    field: page.getByRole("textbox", { name: "Title" }) as HTMLInputElement,
    land: (text: string) => act(() => land.write?.(text)),
    notice: () => page.queryByRole("alert", { name: "Title, changed by another person" }),
    view,
    writes,
  };
}

test("another person's text landing under the reader's typing is shown, theirs kept beside it, and written only when they use it", async () => {
  const user = userEvent.setup({ delay: null });
  const { field, land, notice, view, writes } = heldField();
  await onFakeClock(async () => {
    await user.type(field, ", mine");
    land("Written elsewhere");
    await jump(SAVE_AFTER_MS);
  });
  expect(writes).toEqual([]);
  expect(field.value).toBe("Written elsewhere");
  const kept = notice();
  if (kept === null) throw new Error("no notice beside the field");
  expect(kept.textContent).toContain("Another person changed this while you wrote. Your text:");
  expect(within(kept).getByText("Old name, mine")).toBeDefined();
  await user.tab();
  expect(writes).toEqual([]);
  await user.click(within(kept).getByRole("button", { name: "Use my text" }));
  expect(writes).toEqual(["Old name, mine"]);
  expect(field.value).toBe("Old name, mine");
  expect(notice()).toBeNull();
  land("Old name, mine");
  expect(notice()).toBeNull();
  view.unmount();
  expect(writes).toEqual(["Old name, mine"]);
});

test("keeping the other person's text lets the reader's go, and writes nothing", async () => {
  const user = userEvent.setup({ delay: null });
  const { field, land, notice, view, writes } = heldField();
  await onFakeClock(async () => {
    await user.type(field, ", mine");
    land("Written elsewhere");
  });
  const kept = notice();
  if (kept === null) throw new Error("no notice beside the field");
  await user.click(within(kept).getByRole("button", { name: "Keep their text" }));
  expect(notice()).toBeNull();
  expect(field.value).toBe("Written elsewhere");
  await user.tab();
  view.unmount();
  expect(writes).toEqual([]);
});

test("the answer to a write made as the reader types is their own text, trimmed as it is stored, and leaves the typing alone", async () => {
  const user = userEvent.setup({ delay: null });
  const { field, land, notice, view, writes } = heldField();
  await onFakeClock(async () => {
    await user.type(field, " now ");
    await jump(SAVE_AFTER_MS);
    expect(writes).toEqual(["Old name now"]);
    await user.type(field, "and then");
    land("Old name now");
  });
  expect(notice()).toBeNull();
  expect(field.value).toBe("Old name now and then");
  await user.tab();
  expect(writes).toEqual(["Old name now", "Old name now and then"]);
  view.unmount();
  expect(writes).toEqual(["Old name now", "Old name now and then"]);
});

test("a field taken off the page while its typing waits writes it", async () => {
  const user = userEvent.setup({ delay: null });
  const { field, view, writes } = heldField();
  await onFakeClock(async () => {
    await user.type(field, " now");
    expect(writes).toEqual([]);
    view.unmount();
    expect(writes).toEqual(["Old name now"]);
    await jump(SAVE_AFTER_MS);
  });
  expect(writes).toEqual(["Old name now"]);
});

test("the page going while the typing waits writes it, once", async () => {
  const user = userEvent.setup({ delay: null });
  const { field, view, writes } = heldField();
  await onFakeClock(async () => {
    await user.type(field, " now");
    expect(writes).toEqual([]);
    act(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
    expect(writes).toEqual(["Old name now"]);
    await jump(SAVE_AFTER_MS);
  });
  expect(writes).toEqual(["Old name now"]);
  view.unmount();
  expect(writes).toEqual(["Old name now"]);
});

test("the write the page going makes is let finish as the page goes, and one made while the page stays is not", async () => {
  const user = userEvent.setup({ delay: null });
  const sent: RequestInit[] = [];
  const client = createApiClient(async (_path, init) => {
    sent.push(init ?? {});
    return Response.json({});
  });
  let pressed = 0;
  const view = render(
    <InPlaceField
      label="Title"
      onSave={(title) => {
        pressed += 1;
        void client.send(priorityPatchRequest("rocq-lean", { title }), { key: `press-${pressed}` });
      }}
      value="Old name"
    />
  );
  const field = within(view.container).getByRole("textbox", { name: "Title" });
  await onFakeClock(async () => {
    await user.type(field, ", left{Enter}");
    await user.type(field, ", gone");
    act(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
    await settle();
  });
  view.unmount();
  expect(
    sent.map((init) => ({
      body: init.body,
      key: new Headers(init.headers).get("Idempotency-Key"),
      keepalive: init.keepalive,
      method: init.method,
    }))
  ).toEqual([
    {
      body: JSON.stringify({ title: "Old name, left" }),
      key: "press-1",
      keepalive: undefined,
      method: "PATCH",
    },
    {
      body: JSON.stringify({ title: "Old name, left, gone" }),
      key: "press-2",
      keepalive: true,
      method: "PATCH",
    },
  ]);
});

test.each([
  ["isComposing", COMPOSING],
  ["keyCode 229", KEY_CODE_229],
] as const)(
  "the Enter that ends a composition, marked by %s, neither writes nor leaves the field, and a plain one does both",
  async (_mark, form) => {
    const user = userEvent.setup({ delay: null });
    const { field, view, writes } = heldField();
    await onFakeClock(async () => {
      await user.type(field, ", mine");
      pressInputMethodKey(field, "Enter", form);
      expect(writes).toEqual([]);
      expect(document.activeElement).toBe(field);
      await user.keyboard("{Enter}");
      expect(writes).toEqual(["Old name, mine"]);
      expect(document.activeElement).not.toBe(field);
    });
    view.unmount();
    expect(writes).toEqual(["Old name, mine"]);
  }
);

test("the answer to an earlier write the reader typed back to leaves the later write out, and writes the reader's text again", async () => {
  const user = userEvent.setup({ delay: null });
  const { field, land, notice, view, writes } = heldField();
  await onFakeClock(async () => {
    await user.type(field, " A");
    await jump(SAVE_AFTER_MS);
    await user.type(field, "B");
    await jump(SAVE_AFTER_MS);
    expect(writes).toEqual(["Old name A", "Old name AB"]);
    await user.type(field, "{Backspace}");
    land("Old name A");
    await jump(SAVE_AFTER_MS);
  });
  expect(writes).toEqual(["Old name A", "Old name AB", "Old name A"]);
  land("Old name AB");
  expect(field.value).toBe("Old name A");
  expect(notice()).toBeNull();
  view.unmount();
  expect(writes).toEqual(["Old name A", "Old name AB", "Old name A"]);
});

test("a second change while the notice shows keeps both of the reader's texts, and the one they use is written", async () => {
  const user = userEvent.setup({ delay: null });
  const { field, land, notice, view, writes } = heldField();
  await onFakeClock(async () => {
    await user.type(field, ", mine");
    land("Written elsewhere");
    await user.type(field, ", mine again");
    land("Written elsewhere twice");
    await jump(SAVE_AFTER_MS);
  });
  expect(writes).toEqual([]);
  expect(field.value).toBe("Written elsewhere twice");
  const kept = notice();
  if (kept === null) throw new Error("no notice beside the field");
  expect(kept.textContent).toContain(
    "Another person changed this while you wrote. Your texts, newest first:"
  );
  expect(
    within(kept)
      .getAllByText(/mine/)
      .map((text) => text.textContent)
  ).toEqual(["Written elsewhere, mine again", "Old name, mine"]);
  expect(within(kept).getAllByRole("button", { name: "Keep their text" })).toHaveLength(1);
  const uses = within(kept).getAllByRole("button", { name: "Use this text" });
  expect(uses).toHaveLength(2);
  await user.click(uses[1]);
  expect(writes).toEqual(["Old name, mine"]);
  expect(field.value).toBe("Old name, mine");
  expect(notice()).toBeNull();
  view.unmount();
  expect(writes).toEqual(["Old name, mine"]);
});

function PageHeldField({
  land,
  writes,
}: {
  land: { write?: (text: string) => void };
  writes: string[];
}): ReactNode {
  const [value, setValue] = useState("Old name");
  const [kept, setKept] = useState<readonly string[]>([]);
  const [drawn, setDrawn] = useState(true);
  land.write = setValue;
  return (
    <>
      {drawn ? (
        <InPlaceField
          kept={kept}
          label="Title"
          onKeptChange={setKept}
          onSave={(next) => void writes.push(next)}
          value={value}
        />
      ) : null}
      <button onClick={() => setDrawn((was) => !was)} type="button">
        {drawn ? "Take it off" : "Draw it again"}
      </button>
    </>
  );
}

test("the reader's texts the page keeps outlive the field: drawn again, it shows them again", async () => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const land: { write?: (text: string) => void } = {};
  const view = render(<PageHeldField land={land} writes={writes} />);
  const page = within(view.container);
  const notice = () => page.queryByRole("alert", { name: "Title, changed by another person" });
  await onFakeClock(async () => {
    await user.type(page.getByRole("textbox", { name: "Title" }), ", mine");
    act(() => land.write?.("Written elsewhere"));
  });
  expect(notice()).not.toBeNull();
  await user.click(page.getByRole("button", { name: "Take it off" }));
  expect(notice()).toBeNull();
  await user.click(page.getByRole("button", { name: "Draw it again" }));
  const kept = notice();
  if (kept === null) throw new Error("no notice beside the field drawn again");
  expect(within(kept).getByText("Old name, mine")).toBeDefined();
  await user.click(within(kept).getByRole("button", { name: "Use my text" }));
  expect(writes).toEqual(["Old name, mine"]);
  expect((page.getByRole("textbox", { name: "Title" }) as HTMLInputElement).value).toBe(
    "Old name, mine"
  );
  expect(notice()).toBeNull();
  view.unmount();
  expect(writes).toEqual(["Old name, mine"]);
});

test("a required field the reader empties writes nothing, and left, shows the text it started from again", async () => {
  const user = userEvent.setup({ delay: null });
  const { field, land, notice, view, writes } = heldField(true);
  await onFakeClock(async () => {
    await user.clear(field);
    await jump(SAVE_AFTER_MS);
    land("Written elsewhere");
  });
  expect(writes).toEqual([]);
  expect(notice()).toBeNull();
  expect(field.value).toBe("Written elsewhere");
  await user.clear(field);
  await user.tab();
  expect(writes).toEqual([]);
  expect(field.value).toBe("Written elsewhere");
  view.unmount();
  expect(writes).toEqual([]);
});

function PlacedField({
  land,
  placed,
}: {
  land: { write?: (text: string) => void };
  placed: boolean;
}): ReactNode {
  const [value, setValue] = useState("Old name");
  const [place, setPlace] = useState<HTMLElement | null>(null);
  land.write = setValue;
  return (
    <>
      <section aria-label="Field">
        <InPlaceField
          label="Title"
          noticeAt={placed ? place : undefined}
          onSave={() => undefined}
          value={value}
        />
      </section>
      <section aria-label="Place for the notice" ref={setPlace} />
    </>
  );
}

async function placedField(placed: boolean) {
  const user = userEvent.setup({ delay: null });
  const land: { write?: (text: string) => void } = {};
  const view = render(<PlacedField land={land} placed={placed} />);
  const page = within(view.container);
  const field = page.getByRole("textbox", { name: "Title" });
  await onFakeClock(async () => {
    await user.type(field, ", mine");
    act(() => land.write?.("Written elsewhere"));
  });
  return {
    field,
    notice: page.getByRole("alert", { name: "Title, changed by another person" }),
    place: page.getByRole("region", { name: "Place for the notice" }),
    user,
    view,
  };
}

test("a field given a place for its notice draws it there, and names it as what describes the field", async () => {
  const { field, notice, place, user, view } = await placedField(true);
  expect(within(notice).getByText("Old name, mine")).toBeDefined();
  expect(notice.parentElement).toBe(place);
  expect(notice.id).not.toBe("");
  expect(field.getAttribute("aria-describedby")).toBe(notice.id);
  await user.click(within(notice).getByRole("button", { name: "Keep their text" }));
  expect(place.childNodes).toHaveLength(0);
  expect(field.getAttribute("aria-describedby")).toBeNull();
  view.unmount();
});

test("a field given no place for its notice draws it beside itself, and names it all the same", async () => {
  const { field, notice, view } = await placedField(false);
  expect(within(notice).getByText("Old name, mine")).toBeDefined();
  expect(notice.previousElementSibling?.contains(field)).toBe(true);
  expect(notice.id).not.toBe("");
  expect(field.getAttribute("aria-describedby")).toBe(notice.id);
  view.unmount();
});

test("a write made once the page drew another person's title, and before the field took it in, names the text the field started from", async () => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const froms: string[] = [];
  const land: { write?: (text: string) => void } = {};
  const { beforeEffects, step } = stepBeforeEffects();
  const view = render(<HeldField froms={froms} land={land} step={step} writes={writes} />);
  const page = within(view.container);
  const field = page.getByRole("textbox", { name: "Title" }) as HTMLInputElement;
  await onFakeClock(async () => {
    await user.type(field, ", mine");
    beforeEffects(() => jest.advanceTimersByTime(SAVE_AFTER_MS));
    act(() => land.write?.("Written elsewhere"));
    await jump(SAVE_AFTER_MS);
  });
  expect(writes).toEqual(["Old name, mine"]);
  expect(froms).toEqual(["Old name"]);
  expect(field.value).toBe("Written elsewhere");
  const notice = page.getByRole("alert", { name: "Title, changed by another person" });
  expect(within(notice).getByText("Old name, mine")).toBeDefined();
  await user.tab();
  view.unmount();
  expect(writes).toEqual(["Old name, mine"]);
  expect(froms).toEqual(["Old name"]);
});

test("pagehide between an arrival effect and its draft render does not rebase kept text", async () => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const froms: string[] = [];
  const answers: ((answer: WriteAnswer) => void)[] = [];
  const land: { write?: (text: string) => void } = {};
  const view = render(
    <HeldField
      answers={answers}
      froms={froms}
      land={land}
      pagehideOn="Bob's rename"
      start="Raced title"
      writes={writes}
    />
  );
  const page = within(view.container);
  const field = page.getByRole("textbox", { name: "Title" }) as HTMLInputElement;
  try {
    await onFakeClock(async () => {
      await user.type(field, " two");
      await jump(SAVE_AFTER_MS);
      await answerAt(answers, 0, "refused");
      await user.type(field, "-t");
      act(() => land.write?.("Bob's rename"));
      await jump(SAVE_AFTER_MS);
    });
    expect(field.value).toBe("Bob's rename");
    const notice = page.getByRole("alert", { name: "Title, changed by another person" });
    expect(within(notice).getByText("Raced title two-t")).toBeDefined();
    expect(writes.map((text, at) => ({ from: froms[at], text }))).toEqual([
      { from: "Raced title", text: "Raced title two" },
    ]);
  } finally {
    view.unmount();
  }
  expect(writes).toEqual(["Raced title two"]);
  expect(froms).toEqual(["Raced title"]);
});

test("the answer to an earlier write of the same text leaves Use my text's write out, and that write's landing is the reader's own", async () => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const answers: ((answer: WriteAnswer) => void)[] = [];
  const land: { write?: (text: string) => void } = {};
  const view = render(<HeldField answers={answers} land={land} writes={writes} />);
  const page = within(view.container);
  const field = page.getByRole("textbox", { name: "Title" }) as HTMLInputElement;
  const notice = () => page.queryByRole("alert", { name: "Title, changed by another person" });
  await onFakeClock(async () => {
    await user.type(field, ", mine");
    await jump(SAVE_AFTER_MS);
    act(() => land.write?.("Written elsewhere"));
  });
  const kept = notice();
  if (kept === null) throw new Error("no notice beside the field");
  await user.click(within(kept).getByRole("button", { name: "Use my text" }));
  await onFakeClock(async () => {
    await user.type(field, ", more");
    await jump(SAVE_AFTER_MS);
  });
  expect(writes).toEqual(["Old name, mine", "Old name, mine", "Old name, mine, more"]);
  await answerAt(answers, 0, "refused");
  act(() => land.write?.("Old name, mine"));
  expect(notice()).toBeNull();
  expect(field.value).toBe("Old name, mine, more");
  view.unmount();
});

test("Use my text where the field's own write of that text is still out sends nothing more, and a later text arrives with no notice", async () => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const land: { write?: (text: string) => void } = {};
  const view = render(<HeldField land={land} start="Alice" writes={writes} />);
  const page = within(view.container);
  const field = page.getByRole("textbox", { name: "Title" }) as HTMLInputElement;
  const notice = () => page.queryByRole("alert", { name: "Title, changed by another person" });
  await onFakeClock(async () => {
    await user.clear(field);
    await user.type(field, "Carol");
    await jump(SAVE_AFTER_MS);
    act(() => land.write?.("Bob"));
    await user.clear(field);
    await user.type(field, "Carol");
    await jump(SAVE_AFTER_MS);
  });
  const kept = notice();
  if (kept === null) throw new Error("no notice beside the field");
  await user.click(within(kept).getByRole("button", { name: "Use my text" }));
  expect(notice()).toBeNull();
  act(() => land.write?.("Carol"));
  act(() => land.write?.("Dave"));
  expect(notice()).toBeNull();
  expect(field.value).toBe("Dave");
  view.unmount();
  expect(writes).toEqual(["Carol", "Carol"]);
});

test("a write that ended without landing is not written again once a read shows the write before it", async () => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const answers: ((answer: WriteAnswer) => void)[] = [];
  const land: { write?: (text: string) => void } = {};
  const view = render(<HeldField answers={answers} land={land} start="Old" writes={writes} />);
  const page = within(view.container);
  const field = page.getByRole("textbox", { name: "Title" }) as HTMLInputElement;
  await onFakeClock(async () => {
    await user.clear(field);
    await user.type(field, "A");
    await jump(SAVE_AFTER_MS);
    await user.type(field, "B");
    await jump(SAVE_AFTER_MS);
  });
  expect(writes).toEqual(["A", "AB"]);
  await answerAt(answers, 1, "refused");
  await answerAt(answers, 0, "landed");
  act(() => land.write?.("A"));
  await user.tab();
  expect(writes).toEqual(["A", "AB"]);
  expect(field.value).toBe("AB");
  expect(page.queryByRole("alert", { name: "Title, changed by another person" })).toBeNull();
  view.unmount();
  expect(writes).toEqual(["A", "AB"]);
});

test("each write hands on the text the field held as its edit began, and a field drawn again starts from the server's", async () => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const madeOn: string[] = [];
  const answers: ((answer: WriteAnswer) => void)[] = [];
  const land: { write?: (text: string) => void } = {};
  const held = (
    <HeldField answers={answers} land={land} madeOn={madeOn} start="Old" writes={writes} />
  );
  const view = render(held);
  const field = () => within(view.container).getByRole("textbox", { name: "Title" });
  await onFakeClock(async () => {
    await user.clear(field());
    await user.type(field(), "A");
    await jump(SAVE_AFTER_MS);
  });
  await answerAt(answers, 0, "refused");
  await onFakeClock(async () => {
    await user.type(field(), "B");
    await jump(SAVE_AFTER_MS);
  });
  await answerAt(answers, 1, "refused");
  act(() => land.write?.("Bob"));
  await onFakeClock(async () => {
    await user.type(field(), ", C");
    await jump(SAVE_AFTER_MS);
  });
  act(() => land.write?.("Dave"));
  const notice = within(view.container).getByRole("alert", {
    name: "Title, changed by another person",
  });
  await user.click(within(notice).getByRole("button", { name: "Use my text" }));
  view.unmount();
  const again = render(held);
  await onFakeClock(async () => {
    await user.type(within(again.container).getByRole("textbox", { name: "Title" }), "D");
    await jump(SAVE_AFTER_MS);
  });
  again.unmount();
  expect(writes).toEqual(["A", "AB", "Bob, C", "Bob, C", "OldD"]);
  expect(madeOn).toEqual(["Old", "A", "Bob", "Bob", "Old"]);
});

test("Use my text of typing the field never wrote is made on the text the field took in", async () => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const madeOn: string[] = [];
  const land: { write?: (text: string) => void } = {};
  const view = render(<HeldField land={land} madeOn={madeOn} start="Old" writes={writes} />);
  await onFakeClock(async () => {
    await user.type(within(view.container).getByRole("textbox", { name: "Title" }), ", mine");
    act(() => land.write?.("Bob"));
  });
  const notice = within(view.container).getByRole("alert", {
    name: "Title, changed by another person",
  });
  await user.click(within(notice).getByRole("button", { name: "Use my text" }));
  view.unmount();
  expect(writes).toEqual(["Old, mine"]);
  expect(madeOn).toEqual(["Bob"]);
});

test("a read that answers an earlier write while the reader's typing waits leaves that typing made on the text it began on", async () => {
  const user = userEvent.setup({ delay: null });
  const writes: string[] = [];
  const madeOn: string[] = [];
  const answers: ((answer: WriteAnswer) => void)[] = [];
  const land: { write?: (text: string) => void } = {};
  const view = render(
    <HeldField answers={answers} land={land} madeOn={madeOn} start="Old" writes={writes} />
  );
  const field = within(view.container).getByRole("textbox", { name: "Title" });
  await onFakeClock(async () => {
    await user.clear(field);
    await user.type(field, "A");
    await jump(SAVE_AFTER_MS);
  });
  await answerAt(answers, 0, "landed");
  await onFakeClock(async () => {
    await user.type(field, "B");
    await jump(SAVE_AFTER_MS);
  });
  await answerAt(answers, 1, "refused");
  await onFakeClock(async () => {
    await user.type(field, "C");
    act(() => land.write?.("A"));
    await jump(SAVE_AFTER_MS);
  });
  view.unmount();
  expect(writes).toEqual(["A", "AB", "ABC"]);
  expect(madeOn).toEqual(["Old", "A", "AB"]);
});

function recordingField() {
  const saves: string[] = [];
  const view = render(
    <InPlaceField label="Title" onSave={(next) => void saves.push(next)} value="Old" />
  );
  return { field: within(view.container).getByRole("textbox", { name: "Title" }), saves, view };
}

test("Enter writes what the reader typed once", async () => {
  const user = userEvent.setup();
  const { field, saves, view } = recordingField();
  await user.type(field, " new{Enter}");
  expect(saves).toEqual(["Old new"]);
  view.unmount();
});

test("leaving the field by Tab writes what the reader typed once", async () => {
  const user = userEvent.setup();
  const { field, saves, view } = recordingField();
  await user.type(field, " new");
  await user.tab();
  expect(saves).toEqual(["Old new"]);
  view.unmount();
});

test("Enter after the typing rested writes what the reader typed once", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { field, saves, view } = recordingField();
  try {
    await user.type(field, " new");
    await jump(SAVE_AFTER_MS + 1);
    expect(saves).toEqual(["Old new"]);
    await user.keyboard("{Enter}");
    expect(saves).toEqual(["Old new"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("after the write lands, the next text typed is written once", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const saves: string[] = [];
  const view = render(<Field saves={saves} />);
  const page = within(view.container);
  const field = page.getByRole("textbox", { name: "Title" });
  try {
    await user.type(field, " one");
    await jump(SAVE_AFTER_MS + 1);
    await user.click(page.getByRole("button", { name: "Land the write" }));
    await user.type(field, " two");
    await jump(SAVE_AFTER_MS + 1);
    await user.tab();
    expect(saves).toEqual(["Old name one", "Old name one two"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("typing back to the old text while the write is out writes the old text", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const saves: string[] = [];
  const view = render(<Field saves={saves} />);
  const field = within(view.container).getByRole("textbox", { name: "Title" });
  try {
    await user.type(field, " new");
    await jump(SAVE_AFTER_MS + 1);
    expect(saves).toEqual(["Old name new"]);
    await user.keyboard("{Backspace}".repeat(" new".length));
    expect((field as HTMLInputElement).value).toBe("Old name");
    await user.tab();
    expect(saves).toEqual(["Old name new", "Old name"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("a text written before the value moved is written again when the reader writes it back", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const saves: string[] = [];
  const view = render(<Field saves={saves} />);
  const page = within(view.container);
  const field = page.getByRole("textbox", { name: "Title" });
  try {
    await user.type(field, " one");
    await jump(SAVE_AFTER_MS + 1);
    await user.click(page.getByRole("button", { name: "Land the write" }));
    await user.click(page.getByRole("button", { name: "Write it elsewhere" }));
    expect((field as HTMLInputElement).value).toBe("Written elsewhere");
    await user.clear(field);
    await user.type(field, "Old name one");
    await user.tab();
    expect(saves).toEqual(["Old name one", "Old name one"]);
  } finally {
    realClock();
    view.unmount();
  }
});

function heldServer() {
  const saves: string[] = [];
  const out: { readonly answer: (answer: WriteAnswer) => void; readonly text: string }[] = [];
  let read: (text: string) => void = () => {
    throw new Error("the field has not rendered");
  };
  const ServerField = (): ReactNode => {
    const [value, setValue] = useState("Old");
    read = setValue;
    return (
      <InPlaceField
        label="Title"
        onSave={(next) => {
          saves.push(next);
          const write = Promise.withResolvers<WriteAnswer>();
          out.push({ answer: write.resolve, text: next });
          return write.promise;
        }}
        value={value}
      />
    );
  };
  const view = render(<ServerField />);
  return {
    answer: (text: string) =>
      act(async () => {
        const at = out.map((write) => write.text).indexOf(text);
        const [write] = at === -1 ? [] : out.splice(at, 1);
        if (write === undefined) throw new Error(`no write of ${text} is out`);
        write.answer("landed");
      }),
    field: within(view.container).getByRole<HTMLInputElement>("textbox", { name: "Title" }),
    lands: (text: string) => act(() => read(text)),
    refuse: (text: string) =>
      act(async () => {
        const at = out.map((write) => write.text).lastIndexOf(text);
        const [write] = at === -1 ? [] : out.splice(at, 1);
        if (write === undefined) throw new Error(`no write of ${text} is out`);
        write.answer("refused");
      }),
    saves,
    view,
  };
}

test("typing sends nothing until the typing rests", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { field, saves, view } = heldServer();
  try {
    await user.type(field, " new");
    await jump(SAVE_AFTER_MS / 2);
    expect(saves).toEqual([]);
    await user.type(field, "er");
    await jump(SAVE_AFTER_MS / 2 + 10);
    expect(field.value).toBe("Old newer");
    expect(saves).toEqual([]);
    await jump(SAVE_AFTER_MS / 2);
    expect(saves).toEqual(["Old newer"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("a refused write's text stays in the field, and the next Enter leaves it to the shell's Retry", async () => {
  const user = userEvent.setup();
  const { field, refuse, saves, view } = heldServer();
  try {
    await user.type(field, " new{Enter}");
    expect(saves).toEqual(["Old new"]);
    await refuse("Old new");
    expect(field.value).toBe("Old new");
    await user.type(field, "{Enter}");
    expect(saves).toEqual(["Old new"]);
  } finally {
    view.unmount();
  }
});

test("a refused write's text stays in the field, and the next Tab leaves it to the shell's Retry", async () => {
  const user = userEvent.setup();
  const { field, refuse, saves, view } = heldServer();
  try {
    await user.type(field, " new");
    await user.tab();
    expect(saves).toEqual(["Old new"]);
    await refuse("Old new");
    await user.click(field);
    expect(field.value).toBe("Old new");
    await user.tab();
    expect(saves).toEqual(["Old new"]);
  } finally {
    view.unmount();
  }
});

test("a refused earlier write leaves a later one out", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { field, refuse, saves, view } = heldServer();
  try {
    await user.type(field, " A");
    await jump(SAVE_AFTER_MS + 1);
    await user.type(field, "B");
    await jump(SAVE_AFTER_MS + 1);
    await refuse("Old A");
    await user.tab();
    expect(saves).toEqual(["Old A", "Old AB"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("the answer to an earlier write landing under the reader sends the later text once", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { field, lands, saves, view } = heldServer();
  try {
    await user.type(field, " A");
    await jump(SAVE_AFTER_MS + 1);
    await user.type(field, "B");
    await jump(SAVE_AFTER_MS + 1);
    expect(saves).toEqual(["Old A", "Old AB"]);
    await lands("Old A");
    await user.keyboard("{Enter}");
    expect(saves).toEqual(["Old A", "Old AB"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("an answer to a later write takes every earlier write with it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { field, lands, saves, view } = heldServer();
  try {
    await user.type(field, " A");
    await jump(SAVE_AFTER_MS + 1);
    await user.type(field, "B");
    await jump(SAVE_AFTER_MS + 1);
    await lands("Old AB");
    await user.keyboard("{Backspace}");
    await user.tab();
    expect(saves).toEqual(["Old A", "Old AB", "Old A"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("a stale read landing while a newer write is out leaves the newer text in the field", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { field, lands, saves, view } = heldServer();
  try {
    await user.type(field, " A");
    await jump(SAVE_AFTER_MS + 1);
    await user.type(field, "B");
    await jump(SAVE_AFTER_MS + 1);
    await user.tab();
    await lands("Old A");
    expect(field.value).toBe("Old AB");
    await user.click(field);
    await user.tab();
    expect(saves).toEqual(["Old A", "Old AB"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("a read of a text sent twice answers its earliest send, leaving the later sends out", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { answer, field, lands, saves, view } = heldServer();
  try {
    await user.type(field, " A");
    await jump(SAVE_AFTER_MS + 1);
    await user.type(field, "B");
    await jump(SAVE_AFTER_MS + 1);
    await user.keyboard("{Backspace}");
    await jump(SAVE_AFTER_MS + 1);
    expect(saves).toEqual(["Old A", "Old AB", "Old A"]);
    await answer("Old A");
    await lands("Old A");
    await answer("Old AB");
    await lands("Old AB");
    await user.keyboard("{Enter}");
    expect(saves).toEqual(["Old A", "Old AB", "Old A"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("a read of the earlier of two landed writes leaves the later text standing, and writes nothing more", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { answer, field, lands, saves, view } = heldServer();
  try {
    await user.type(field, " A");
    await jump(SAVE_AFTER_MS + 1);
    await user.type(field, "B");
    await jump(SAVE_AFTER_MS + 1);
    await answer("Old A");
    await answer("Old AB");
    await lands("Old A");
    expect(field.value).toBe("Old AB");
    await user.keyboard("{Enter}");
    expect(saves).toEqual(["Old A", "Old AB"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("a read of a text the field wrote before its landed newer one leaves the newer text standing", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { answer, field, lands, saves, view } = heldServer();
  try {
    await user.type(field, " X");
    await jump(SAVE_AFTER_MS + 1);
    await user.keyboard("{Backspace}{Backspace}");
    await jump(SAVE_AFTER_MS + 1);
    await user.tab();
    expect(saves).toEqual(["Old X", "Old"]);
    await answer("Old X");
    await answer("Old");
    await lands("Old X");
    expect(field.value).toBe("Old");
    await user.click(field);
    await user.tab();
    expect(saves).toEqual(["Old X", "Old"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("another writer's text landing while a write is out is shown, and the reader's text is kept beside it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { field, lands, saves, view } = heldServer();
  try {
    await user.type(field, " one");
    await jump(SAVE_AFTER_MS + 1);
    await lands("Written elsewhere");
    expect(field.value).toBe("Written elsewhere");
    await user.tab();
    expect(saves).toEqual(["Old one"]);
    const notice = within(view.container).getByRole("alert", {
      name: "Title, changed by another person",
    });
    await user.click(within(notice).getByRole("button", { name: "Use my text" }));
    expect(field.value).toBe("Old one");
    expect(saves).toEqual(["Old one", "Old one"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("a refused text a Retry from the indicator lands after a newer one reads as another writer's text", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { answer, field, lands, refuse, saves, view } = heldServer();
  try {
    await user.type(field, " A");
    await jump(SAVE_AFTER_MS + 1);
    await refuse("Old A");
    await user.type(field, "B");
    await jump(SAVE_AFTER_MS + 1);
    await user.tab();
    expect(saves).toEqual(["Old A", "Old AB"]);
    await answer("Old AB");
    await lands("Old AB");
    await lands("Old A");
    expect(field.value).toBe("Old A");
    await user.click(field);
    await user.tab();
    expect(saves).toEqual(["Old A", "Old AB"]);
  } finally {
    realClock();
    view.unmount();
  }
});
