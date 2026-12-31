import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { Schema } from "@legion/proof-editor/display";
import type { Window as HappyDOMWindow } from "happy-dom";
import { ApiError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { pictureClassName } from "../refs/DispatchPicture";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { issueSummaryQuery, watchPicturePath } from "../refs/reference-target";
import { type DispatchReferenceRoute, referencedArtifact } from "../refs/routes";
import { pictureView, type WatchPicture } from "./picture-view";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const schema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    image: {
      atom: true,
      attrs: { src: { default: "" }, alt: { default: "" }, title: { default: "" } },
      group: "inline",
      inline: true,
      toDOM: (node) => ["img", { ...node.attrs }],
    },
  },
});

function picture(src: string, alt = "") {
  return schema.node("image", { alt, src });
}

const noCaret = () => {};
const pinnedPicture = (
  route: DispatchReferenceRoute,
  onPicture: (src: string | undefined) => void
) => {
  if (referencedArtifact(route)?.version === undefined) {
    throw new Error("expected a pinned picture");
  }
  return watchPicturePath(new DispatchQueryClient(), route, onPicture);
};

function fakeWatch(initial?: string) {
  const fake = {
    asked: [] as string[],
    report: (_src: string | undefined) => {},
    stopped: 0,
    watch: (route: DispatchReferenceRoute, onPicture: (src: string | undefined) => void) => {
      fake.asked.push(route.kind === "artifact" ? `${route.key}/${route.slug}` : route.kind);
      fake.report = onPicture;
      onPicture(initial);
      return () => {
        fake.stopped += 1;
      };
    },
  };
  return fake;
}

function wrapper(src: string, alt = ""): HTMLElement {
  const { dom } = pictureView(picture(src, alt), document, noCaret, pinnedPicture);
  if (!(dom instanceof HTMLElement) || dom.tagName !== "SPAN") {
    throw new Error(`the view's dom is not a wrapper span: ${(dom as Element).outerHTML}`);
  }
  return dom;
}

function pictureOf(dom: HTMLElement): HTMLImageElement {
  const img = dom.querySelector("img");
  if (img === null) throw new Error(`no <img> in ${dom.outerHTML}`);
  return img;
}

function linkOf(dom: HTMLElement): HTMLAnchorElement {
  const link = dom.querySelector("a");
  if (link === null) throw new Error(`no <a> in ${dom.outerHTML}`);
  return link;
}

const testWindow = window as unknown as HappyDOMWindow;
let pageBefore = "about:blank";

beforeEach(() => {
  pageBefore = window.location.href;
  testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-1/spec");
});

afterEach(() => {
  testWindow.happyDOM.setURL(pageBefore);
});

test.each([
  ["shot.png", "shot.png"],
  ["  ", "picture"],
  [" shot.png ", "shot.png"],
])("a pending picture with alt %p shows Uploading <caption>… with no image", (alt, caption) => {
  const latest = fakeWatch();
  const view = pictureView(
    picture("pending-upload:01234567-89ab-4cde-8fab-0123456789ab", alt),
    document,
    noCaret,
    latest.watch
  );
  const dom = view.dom as HTMLElement;

  expect(dom.tagName).toBe("SPAN");
  expect(dom).toHaveAttribute("data-dispatch-pending-picture", "");
  expect(dom).toHaveAttribute("role", "img");
  expect(dom).toHaveAttribute("aria-label", `Uploading ${caption}`);
  expect(dom.textContent).toBe(`Uploading ${caption}…`);
  expect(dom.querySelector("img")).toBeNull();
  expect(latest.asked).toEqual([]);
  expect(view.contentDOM).toBeUndefined();
  expect(view.update).toBeUndefined();
  dom.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0 }));
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
});

test("an issue's picture at a version draws from the version's bytes route, captioned by its alt", () => {
  const dom = wrapper("dispatch://CORE-1/artifact/shot-png@v1", "shot.png");

  expect(dom.getAttribute("data-dispatch-doc-picture")).toBe(
    "dispatch://CORE-1/artifact/shot-png@v1"
  );
  const img = pictureOf(dom);
  expect(img.getAttribute("src")).toBe("/api/v1/issues/CORE-1/artifacts/shot-png/versions/1");
  expect(img.getAttribute("alt")).toBe("shot.png");
  expect(img.getAttribute("loading")).toBe("lazy");
  expect(img.className).toBe(pictureClassName);
  expect(img.hasAttribute("title")).toBe(false);
  expect(dom.textContent).toBe("");
});

test("a leaf view: no contentDOM, no update, events on the picture kept", () => {
  let caretPlaced = 0;
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png@v1", "shot.png"),
    document,
    () => {
      caretPlaced += 1;
    },
    pinnedPicture
  );

  expect(view.contentDOM).toBeUndefined();
  expect(view.update).toBeUndefined();
  const img = pictureOf(view.dom as HTMLElement);
  const click = new MouseEvent("mousedown", { bubbles: true, button: 0 });
  img.dispatchEvent(click);
  expect(view.stopEvent?.(click)).toBe(false);
  expect(caretPlaced).toBe(0);
});

test("an empty caption falls back to the artifact's slug", () => {
  const img = pictureOf(wrapper("dispatch://CORE-1/artifact/shot-png@v1", "  "));

  expect(img.getAttribute("alt")).toBe("shot-png");
});

test("a project document's picture draws from the project's bytes route", () => {
  const img = pictureOf(wrapper("dispatch://CORE/artifact/design@v2", "design"));

  expect(img.getAttribute("src")).toBe("/api/v1/projects/CORE/artifacts/design/versions/2");
});

test("a version the browser cannot draw becomes a link to the artifact's page", () => {
  let caretPlaced = 0;
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/notes-md@v1", "notes.md"),
    document,
    () => {
      caretPlaced += 1;
    },
    pinnedPicture
  );
  const dom = view.dom as HTMLElement;

  pictureOf(dom).dispatchEvent(new Event("error"));

  const link = linkOf(dom);
  expect(link.getAttribute("href")).toBe("/issues/CORE-1/artifacts/notes-md?v=1");
  expect(link.getAttribute("data-dispatch-href")).toBe("dispatch://CORE-1/artifact/notes-md@v1");
  expect(link.textContent).toBe("CORE-1 notes-md");
  expect(link.draggable).toBe(false);
  expect(dom.querySelector("img")).toBeNull();
  expect(dom.childNodes.length).toBe(1);
  const click = new MouseEvent("mousedown", { bubbles: true, button: 0 });
  link.dispatchEvent(click);
  expect(view.stopEvent?.(click)).toBe(true);
  expect(caretPlaced).toBe(1);
  link.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, button: 2 }));
  expect(caretPlaced).toBe(1);
});

test("an error raised as the source is set is not missed", () => {
  testWindow.happyDOM.setURL("about:blank");

  const dom = wrapper("dispatch://CORE-1/artifact/notes-md@v1", "notes.md");

  expect(dom.querySelector("img")).toBeNull();
  expect(linkOf(dom).getAttribute("href")).toBe("/issues/CORE-1/artifacts/notes-md?v=1");
});

test("a source that names no artifact is a link at once", () => {
  const source = "dispatch://CORE-1/ask/a1";
  const dom = wrapper(source, "notes.md");

  expect(dom.getAttribute("data-dispatch-doc-picture")).toBe(source);
  expect(dom.querySelector("img")).toBeNull();
  const link = linkOf(dom);
  expect(link.getAttribute("href")).toBe("/issues/CORE-1/asks/a1");
  expect(link.getAttribute("data-dispatch-href")).toBe(source);
  expect(link.textContent).toBe("CORE-1 ask");
});

test("a source that pins no version is its link until the latest version is known, then follows it", () => {
  const latest = fakeWatch();
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png", "shot.png"),
    document,
    noCaret,
    latest.watch
  );
  const dom = view.dom as HTMLElement;

  expect(latest.asked).toEqual(["CORE-1/shot-png"]);
  expect(linkOf(dom).getAttribute("href")).toBe("/issues/CORE-1/artifacts/shot-png");

  latest.report("/api/v1/issues/CORE-1/artifacts/shot-png/versions/3");
  const img = pictureOf(dom);
  expect(img.getAttribute("src")).toBe("/api/v1/issues/CORE-1/artifacts/shot-png/versions/3");
  expect(img.getAttribute("alt")).toBe("shot.png");
  expect(dom.querySelector("a")).toBeNull();
  const press = new MouseEvent("mousedown", { bubbles: true, button: 0 });
  img.dispatchEvent(press);
  expect(view.stopEvent?.(press)).toBe(false);

  latest.report("/api/v1/issues/CORE-1/artifacts/shot-png/versions/4");
  expect(pictureOf(dom).getAttribute("src")).toBe(
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/4"
  );
  latest.report(undefined);
  expect(dom.querySelector("img")).toBeNull();
  expect(linkOf(dom).getAttribute("data-dispatch-href")).toBe(
    "dispatch://CORE-1/artifact/shot-png"
  );

  view.destroy?.();
  expect(latest.stopped).toBe(1);
});

test("a source that pins no version draws at once when its latest version is already known", () => {
  const latest = fakeWatch("/api/v1/issues/CORE-1/artifacts/shot-png/versions/2");
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png", "shot.png"),
    document,
    noCaret,
    latest.watch
  );

  expect(pictureOf(view.dom as HTMLElement).getAttribute("src")).toBe(
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/2"
  );
});

test("destroying the view closes the full-size layer its picture opened", () => {
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png@v1", "shot.png"),
    document,
    noCaret,
    pinnedPicture
  );
  pictureOf(view.dom as HTMLElement).dispatchEvent(
    new MouseEvent("click", { bubbles: true, button: 0, cancelable: true })
  );
  expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();

  view.destroy?.();
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
});

test("only the picture that opened the full-size layer closes it", () => {
  const view = (src: string) =>
    pictureView(picture(src, "shot.png"), document, noCaret, pinnedPicture);
  const first = view("dispatch://CORE-1/artifact/shot-png@v1");
  const second = view("dispatch://CORE-1/artifact/shot-png@v2");
  const click = () => new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
  pictureOf(first.dom as HTMLElement).dispatchEvent(click());
  pictureOf(second.dom as HTMLElement).dispatchEvent(click());
  expect(document.querySelectorAll('[data-testid="picture-lightbox"]')).toHaveLength(1);

  second.destroy?.();
  expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();
  first.destroy?.();
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
});

test("a refused read of the pictured version closes the image and its lightbox", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const attempts: string[] = [];
  const stop = client.onAttempt((key) => attempts.push(key));
  client.setQueryData(issueSummaryQuery("CORE-1").queryKey, {
    documents: [
      {
        id: "shot",
        kind: "image",
        latest_version: 2,
        name: "shot.png",
        primary: false,
        slug: "shot-png",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png@v1", "shot.png"),
    document,
    noCaret,
    (route, onPicture) => watchPicturePath(client, route, onPicture)
  );
  const dom = view.dom as HTMLElement;
  const readVersion = (version: number) =>
    client.fetchQuery({
      queryKey: ["artifact", "shot", "version", version, "bytes"],
      queryFn: () => Promise.reject(new ApiError(403, { error: "no" })),
    });
  try {
    const img = pictureOf(dom);
    expect(attempts).toEqual([]);
    await expect(readVersion(2)).rejects.toBeInstanceOf(ApiError);
    expect(pictureOf(dom)).toBe(img);
    img.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0, cancelable: true }));
    expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();
    await expect(readVersion(1)).rejects.toBeInstanceOf(ApiError);
    expect(dom.querySelector("img")).toBeNull();
    expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
    expect(linkOf(dom).getAttribute("href")).toBe("/issues/CORE-1/artifacts/shot-png?v=1");
  } finally {
    view.destroy?.();
    stop();
    client.clear();
  }
});

test("a replaced version's late load error leaves the newer picture, and a failed load draws again on its next report", () => {
  const latest = fakeWatch("/api/v1/issues/CORE-1/artifacts/shot-png/versions/3");
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png", "shot.png"),
    document,
    noCaret,
    latest.watch
  );
  const dom = view.dom as HTMLElement;
  const v3 = pictureOf(dom);

  latest.report("/api/v1/issues/CORE-1/artifacts/shot-png/versions/4");
  v3.dispatchEvent(new Event("error"));
  const v4 = pictureOf(dom);
  expect(v4.getAttribute("src")).toBe("/api/v1/issues/CORE-1/artifacts/shot-png/versions/4");

  v4.dispatchEvent(new Event("error"));
  expect(dom.querySelector("img")).toBeNull();
  latest.report("/api/v1/issues/CORE-1/artifacts/shot-png/versions/4");
  expect(pictureOf(dom).getAttribute("src")).toBe(
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/4"
  );
});

test("a plain click on a picture opens it at full size; a modified click does not", () => {
  const img = pictureOf(wrapper("dispatch://CORE-1/artifact/shot-png@v1", "shot.png"));

  img.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0, ctrlKey: true }));
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();

  const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
  img.dispatchEvent(click);
  expect(click.defaultPrevented).toBe(true);
  const lightbox = document.querySelector<HTMLDialogElement>('[data-testid="picture-lightbox"]');
  expect(lightbox?.open).toBe(true);
  expect(lightbox?.getAttribute("aria-label")).toBe("shot.png");
  expect(lightbox?.querySelector("img")?.getAttribute("src")).toBe(
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1"
  );
  img.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0, cancelable: true }));
  expect(document.querySelectorAll('[data-testid="picture-lightbox"]')).toHaveLength(1);
  lightbox?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
});

test("a picture from elsewhere, or a reference the grammar refuses, is drawn by the schema", () => {
  for (const source of [
    "https://example.invalid/logo.png",
    "logo.png",
    "dispatch://not a reference",
  ]) {
    const view = pictureView(picture(source, "logo"), document, noCaret, pinnedPicture);
    const dom = view.dom as HTMLElement;

    expect(dom.tagName).toBe("IMG");
    expect(dom.getAttribute("src")).toBe(source);
    expect(dom.getAttribute("alt")).toBe("logo");
    expect(dom.hasAttribute("data-dispatch-doc-picture")).toBe(false);
    expect(view.stopEvent).toBeUndefined();
  }
});

function linkedPicture(src: string, alt: string, link: string, linkTitle = "") {
  const schema = loadedEngine()?.schema;
  if (schema === undefined) throw new Error("the Markdown engine did not load");
  return schema.node("image", { alt, link, linkTitle, src });
}

function linkedView(
  src: string,
  link: string,
  watch: WatchPicture = pinnedPicture,
  caret = noCaret
) {
  const view = pictureView(linkedPicture(src, "shot.png", link, "lt"), document, caret, watch);
  const anchor = view.dom as HTMLElement;
  const wrapper = anchor.querySelector<HTMLElement>("[data-dispatch-doc-picture]");
  if (anchor.tagName !== "A" || wrapper?.parentElement !== anchor) {
    throw new Error(`the view is no link holding the picture's wrapper: ${anchor.outerHTML}`);
  }
  return { anchor, view, wrapper };
}

test("a linked picture from another website is the schema's drawing: the picture inside its link", () => {
  const view = pictureView(
    linkedPicture("https://example.invalid/logo.png", "logo", "https://u.com", "lt"),
    document,
    noCaret,
    pinnedPicture
  );
  const anchor = view.dom as HTMLElement;

  expect(anchor.tagName).toBe("A");
  expect(anchor.getAttribute("href")).toBe("https://u.com");
  expect(anchor.getAttribute("title")).toBe("lt");
  expect(anchor.querySelector("img")?.getAttribute("src")).toBe("https://example.invalid/logo.png");
  expect(view.stopEvent).toBeUndefined();
});

test("a linked Dispatch picture at a version is drawn inside its link, whose click is the link's", () => {
  let caretPlaced = 0;
  const { anchor, view, wrapper } = linkedView(
    "dispatch://CORE-1/artifact/shot-png@v1",
    "https://u.com",
    pinnedPicture,
    () => {
      caretPlaced += 1;
    }
  );

  expect(anchor.getAttribute("href")).toBe("https://u.com");
  expect(anchor.getAttribute("title")).toBe("lt");
  expect(wrapper.getAttribute("data-dispatch-doc-picture")).toBe(
    "dispatch://CORE-1/artifact/shot-png@v1"
  );
  const img = pictureOf(wrapper);
  expect(img.getAttribute("src")).toBe("/api/v1/issues/CORE-1/artifacts/shot-png/versions/1");
  expect(img.className).toBe(pictureClassName);
  const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
  img.dispatchEvent(click);
  expect(click.defaultPrevented).toBe(false);
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
  const press = new MouseEvent("mousedown", { bubbles: true, button: 0 });
  img.dispatchEvent(press);
  expect(view.stopEvent?.(press)).toBe(false);
  expect(caretPlaced).toBe(0);
});

test("a linked Dispatch picture that pins no version is its short form inside the link until its latest version is known", () => {
  const latest = fakeWatch();
  const { anchor, view, wrapper } = linkedView(
    "dispatch://CORE-1/artifact/shot-png",
    "https://u.com",
    latest.watch
  );

  expect(wrapper.textContent).toBe("CORE-1 shot-png");
  expect(wrapper.firstElementChild?.tagName).toBe("SPAN");
  expect(anchor.querySelectorAll("a")).toHaveLength(0);
  const press = new MouseEvent("mousedown", { bubbles: true, button: 0 });
  wrapper.firstElementChild?.dispatchEvent(press);
  expect(view.stopEvent?.(press)).toBe(false);

  latest.report("/api/v1/issues/CORE-1/artifacts/shot-png/versions/3");
  const img = pictureOf(wrapper);
  expect(img.getAttribute("src")).toBe("/api/v1/issues/CORE-1/artifacts/shot-png/versions/3");
  const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
  img.dispatchEvent(click);
  expect(click.defaultPrevented).toBe(false);
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();

  latest.report(undefined);
  expect(wrapper.textContent).toBe("CORE-1 shot-png");
  expect(anchor.querySelectorAll("a")).toHaveLength(0);
  view.destroy?.();
  expect(latest.stopped).toBe(1);
});

test("a linked Dispatch picture whose version fails is its short form inside the link", () => {
  const { anchor, wrapper } = linkedView("dispatch://CORE-1/artifact/notes-md@v1", "https://u.com");

  pictureOf(wrapper).dispatchEvent(new Event("error"));

  expect(wrapper.querySelector("img")).toBeNull();
  expect(wrapper.textContent).toBe("CORE-1 notes-md");
  expect(wrapper.firstElementChild?.tagName).toBe("SPAN");
  expect(anchor.querySelectorAll("a")).toHaveLength(0);
  expect(anchor.getAttribute("href")).toBe("https://u.com");
});

test("a Dispatch picture linked to dispatch:// carries the address its click opens", () => {
  const { anchor, wrapper } = linkedView(
    "dispatch://CORE-1/artifact/shot-png@v1",
    "dispatch://CORE-2"
  );

  expect(anchor.getAttribute("data-dispatch-href")).toBe("dispatch://CORE-2");
  expect(pictureOf(wrapper).getAttribute("src")).toBe(
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1"
  );
});

test("a linked Dispatch picture makes no picture of its dispatch:// source", () => {
  const made = spyOn(document, "createElement");
  let pictures: HTMLElement[];
  try {
    linkedView("dispatch://CORE-1/artifact/shot-png@v1", "https://u.com");
    linkedView("dispatch://CORE-1/artifact/shot-png", "dispatch://CORE-2", fakeWatch().watch);
    pictures = made.mock.results
      .map(({ value }) => value as HTMLElement)
      .filter((element) => element.tagName === "IMG");
  } finally {
    made.mockRestore();
  }

  expect(pictures.map((picture) => picture.getAttribute("src"))).toEqual([
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1",
  ]);
});

test("a link no text link would draw draws no anchor: the picture is drawn as an unlinked one", () => {
  const web = pictureView(
    linkedPicture("https://example.invalid/logo.png", "logo", "javascript:alert(1)"),
    document,
    noCaret,
    pinnedPicture
  );
  expect((web.dom as HTMLElement).tagName).toBe("IMG");

  const dispatch = pictureView(
    linkedPicture("dispatch://CORE-1/artifact/shot-png@v1", "shot.png", "javascript:alert(1)"),
    document,
    noCaret,
    pinnedPicture
  );
  const wrapper = dispatch.dom as HTMLElement;
  expect(wrapper.tagName).toBe("SPAN");
  expect(wrapper.querySelector("a")).toBeNull();
  const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
  pictureOf(wrapper).dispatchEvent(click);
  expect(click.defaultPrevented).toBe(true);
  expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();
  dispatch.destroy?.();
});

test("an unlinked Dispatch picture of the editor's own schema keeps its full-size view and its caret", () => {
  let caretPlaced = 0;
  const view = pictureView(
    linkedPicture("dispatch://CORE-1/artifact/shot-png@v1", "shot.png", ""),
    document,
    () => {
      caretPlaced += 1;
    },
    pinnedPicture
  );
  const wrapper = view.dom as HTMLElement;
  expect(wrapper.tagName).toBe("SPAN");

  const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
  pictureOf(wrapper).dispatchEvent(click);
  expect(click.defaultPrevented).toBe(true);
  expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();

  pictureOf(wrapper).dispatchEvent(new Event("error"));
  const link = linkOf(wrapper);
  expect(link.getAttribute("href")).toBe("/issues/CORE-1/artifacts/shot-png?v=1");
  link.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, button: 0 }));
  expect(caretPlaced).toBe(1);
  view.destroy?.();
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
});
