import { afterEach, expect, spyOn, test } from "bun:test";
import { answerLostWords, keepLostWords } from "@legion/proof-editor/lost-words";
// biome-ignore lint/style/noRestrictedImports: user-event counts the clicks on one element only, and the second click of a pair lands on the row that took the first one's place.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { stubFailedCopy } from "../../__tests__/clipboard";
import { refuseToStore } from "../../__tests__/counting-storage";
import { LostWords } from "./LostWords";

const LOGIN = "robin";
const LONG = "Carry a second rope because the rail of the red bridge is loose on the left side.";

afterEach(() => {
  cleanup();
  localStorage.clear();
});

const piece = (key: string, text: string, after = "above") => ({
  block: key,
  key,
  letters: [],
  place: { after },
  text,
});

const keep = (artifactId: string, ...pieces: ReturnType<typeof piece>[]) =>
  act(() => keepLostWords(artifactId, LOGIN, pieces));

test("one line names the removed words, cut at a word, and a press opens them whole", async () => {
  const user = userEvent.setup();
  const artifactId = "lost-words-one";
  render(<LostWords artifactId={artifactId} login={LOGIN} putBack={undefined} />);
  expect(screen.queryByRole("region")).toBeNull();

  keep(artifactId, piece("1:1", LONG));

  const notice = within(screen.getByRole("region"));
  const line = notice.getByRole("button", {
    name: "Your words were removed: “Carry a second rope because the rail of…”",
  });
  expect(line).toHaveAttribute("aria-expanded", "false");
  expect(notice.queryByText(LONG)).toBeNull();

  await user.click(line);

  expect(line).toHaveAttribute("aria-expanded", "true");
  expect(line).toHaveTextContent(/^Your words were removed:$/u);
  expect(notice.getByText(LONG)).toBeInTheDocument();
});

test("a screen reader hears the first line once, whatever happens to the notice after it", async () => {
  const user = userEvent.setup();
  const artifactId = "lost-words-said-once";
  const { container } = render(
    <LostWords artifactId={artifactId} login={LOGIN} putBack={undefined} />
  );
  const spoken = () => [...container.querySelectorAll("[aria-live], [role=status], [role=alert]")];
  const [region] = spoken() as [Element];
  expect(region, "the region stands before the notice does").toBeEmptyDOMElement();
  const said: (string | null)[] = [];
  const watch = new MutationObserver(() => said.push(region.textContent));
  watch.observe(region, { characterData: true, childList: true, subtree: true });

  keep(artifactId, piece("1:1", "Carry a rope."));
  await user.click(screen.getByRole("button", { name: /Your words were removed/u }));
  await user.click(screen.getByRole("button", { name: "Copy" }));
  keep(artifactId, piece("1:9", "Bring water."));
  await user.click(screen.getByRole("button", { name: /2 pieces/u }));
  await waitFor(() => expect(said).toHaveLength(1));

  expect(said).toEqual(["Your words were removed: “Carry a rope.”"]);
  expect(spoken()).toEqual([region]);
  watch.disconnect();
});

test("several pieces open to a list in which each has its own actions", async () => {
  const user = userEvent.setup();
  const artifactId = "lost-words-several";
  render(<LostWords artifactId={artifactId} login={LOGIN} putBack={undefined} />);
  keep(artifactId, piece("1:1", "first"), piece("1:5", "second"), piece("1:9", "third"));
  const notice = within(screen.getByRole("region"));
  expect(notice.queryByRole("button", { name: "Copy" })).toBeNull();

  await user.click(notice.getByRole("button", { name: "3 pieces of your text were removed" }));
  const [, second] = notice.getAllByRole("listitem");
  await user.click(within(second as HTMLElement).getByRole("button", { name: "Dismiss" }));

  expect(notice.getAllByRole("listitem").map((item) => item.firstChild?.textContent)).toEqual([
    "first",
    "third",
  ]);
});

test("Put back takes the notice away once the words are in the document, and not before", async () => {
  const user = userEvent.setup();
  const artifactId = "lost-words-put-back";
  let writable = false;
  const asked: string[] = [];
  const view = render(
    <LostWords
      artifactId={artifactId}
      login={LOGIN}
      putBack={({ place, text }) => {
        asked.push(`${text} after ${[place.after, ...(place.behind ?? [])].join(", ")}`);
        return writable ? ["new"] : undefined;
      }}
    />
  );
  keep(artifactId, piece("1:1", "first"), piece("1:5", "second"));
  await user.click(screen.getByRole("button", { name: /2 pieces/u }));
  const putFirstBack = () => screen.getAllByRole("button", { name: "Put back" })[0] as HTMLElement;
  await user.click(putFirstBack());
  expect(screen.getAllByRole("listitem")).toHaveLength(2);

  writable = true;
  await user.click(putFirstBack());
  await user.click(putFirstBack());

  expect(asked).toEqual(["first after above", "first after above", "second after above, new"]);
  expect(screen.queryByRole("region")).toBeNull();

  view.rerender(<LostWords artifactId={artifactId} login={LOGIN} putBack={undefined} />);
  keep(artifactId, piece("2:1", "third"));
  expect(screen.queryByRole("button", { name: "Put back" })).toBeNull();
  expect(screen.getByRole("button", { name: "Dismiss" })).toBeInTheDocument();
});

for (const name of ["Dismiss", "Put back"]) {
  test(`a double click on ${name} answers one piece, and the next click answers the next`, async () => {
    const user = userEvent.setup();
    const artifactId = `lost-words-double-${name}`;
    render(<LostWords artifactId={artifactId} login={LOGIN} putBack={() => ["new"]} />);
    keep(artifactId, piece("1:1", "first"), piece("1:5", "second"), piece("1:9", "third"));
    await user.click(screen.getByRole("button", { name: /3 pieces/u }));
    const top = () => screen.getAllByRole("button", { name })[0] as HTMLElement;

    fireEvent.click(top(), { detail: 1 });
    fireEvent.click(top(), { detail: 2 });
    expect(screen.getAllByRole("listitem")).toHaveLength(2);

    fireEvent.click(top(), { detail: 1 });
    expect(screen.queryAllByRole("listitem")).toHaveLength(0);
    expect(screen.getByText(/third/u)).toBeInTheDocument();
  });
}

test("a double click leaves the words open, and a key press, which has no count, closes them", async () => {
  const user = userEvent.setup();
  const artifactId = "lost-words-double-open";
  render(<LostWords artifactId={artifactId} login={LOGIN} putBack={undefined} />);
  keep(artifactId, piece("1:1", LONG));
  const line = screen.getByRole("button", { name: /Your words were removed/u });

  await user.dblClick(line);
  expect(line).toHaveAttribute("aria-expanded", "true");

  await user.keyboard("{Enter}");
  expect(line).toHaveAttribute("aria-expanded", "false");
});

test("words that the browser's storage refuses say that they stay in this tab only", async () => {
  const user = userEvent.setup();
  const artifactId = "lost-words-not-stored";
  const warning = "Your browser could not keep this text. Copy it before you leave the page.";
  const { container } = render(
    <LostWords artifactId={artifactId} login={LOGIN} putBack={undefined} />
  );
  keep(artifactId, piece("1:1", "first"));
  expect(screen.queryByText(warning)).toBeNull();
  act(() => answerLostWords(artifactId, "1:1"));

  const refusal = refuseToStore();
  const logged = spyOn(console, "error").mockImplementation(() => {});
  try {
    keep(artifactId, piece("2:1", "second"));
    const notice = within(screen.getByRole("region"));
    expect(notice.getByText(warning)).toBeInTheDocument();
    expect(container.querySelector("[aria-live]")).toHaveTextContent(
      `Your words were removed: “second” ${warning}`
    );

    keep(artifactId, piece("2:5", "third"));
    expect(notice.getAllByText(warning), "under the closed line").toHaveLength(1);
    await user.click(notice.getByRole("button", { name: /2 pieces/u }));
    expect(notice.getAllByText(warning), "under each piece").toHaveLength(2);
  } finally {
    refusal.mockRestore();
    logged.mockRestore();
  }
});

test("the page's scrolling counts the notice for as long as it stands", () => {
  const artifactId = "lost-words-room";
  const { style } = document.documentElement;
  render(<LostWords artifactId={artifactId} login={LOGIN} putBack={undefined} />);
  const room = () => [
    style.getPropertyValue("scroll-padding-top"),
    style.getPropertyValue("--document-line-room"),
  ];
  expect(room()).toEqual(["", ""]);
  const height = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 0, 0, 43.2)
  );
  try {
    keep(artifactId, piece("1:1", "first"));
  } finally {
    height.mockRestore();
  }

  expect(room()).toEqual(["var(--document-line-room)", expect.stringMatching(/ \+ 44px\)$/u)]);

  act(() => answerLostWords(artifactId, "1:1"));
  expect(room()).toEqual(["", ""]);
});

test("a copy that fails opens the words, so that the person can select them", async () => {
  const user = userEvent.setup();
  const restoreCopy = stubFailedCopy();
  const artifactId = "lost-words-copy-fails";
  render(<LostWords artifactId={artifactId} login={LOGIN} putBack={undefined} />);
  keep(artifactId, piece("1:1", LONG));
  try {
    await user.click(screen.getByRole("button", { name: "Copy" }));
    expect(await screen.findByText(/could not be copied/u)).toBeInTheDocument();
    expect(screen.getByText(LONG)).toBeInTheDocument();
  } finally {
    restoreCopy();
  }
});

test("another person's removed words are not drawn", () => {
  const artifactId = "lost-words-other-person";
  render(<LostWords artifactId={artifactId} login="sam" putBack={undefined} />);
  keep(artifactId, piece("1:1", "first"));
  expect(screen.queryByRole("region")).toBeNull();
});
