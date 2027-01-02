import type { ReactNode } from "react";

interface Part {
  readonly tag: "circle" | "path";
  readonly attributes: Readonly<Record<string, string>>;
}

const ring: Part = {
  tag: "circle",
  attributes: {
    cx: "8",
    cy: "8",
    fill: "none",
    r: "6.25",
    stroke: "currentColor",
    "stroke-width": "1.5",
  },
};
const dashed: Part = {
  tag: "circle",
  attributes: {
    ...ring.attributes,
    "stroke-dasharray": "2.45 1.83",
    "stroke-linecap": "butt",
  },
};

function disc(radius: string): Part {
  return {
    tag: "circle",
    attributes: { cx: "8", cy: "8", fill: "currentColor", r: radius, stroke: "none" },
  };
}

function pie(quarters: 1 | 2 | 3): Part {
  const end = { 1: "11.75 8", 2: "8 11.75", 3: "4.25 8" }[quarters];
  return {
    tag: "path",
    attributes: {
      d: `M8 8V4.25A3.75 3.75 0 ${quarters === 3 ? 1 : 0} 1 ${end}Z`,
      fill: "currentColor",
      stroke: "none",
    },
  };
}

const shapes = {
  triage: [dashed, disc("1.75")],
  icebox: [
    dashed,
    {
      tag: "path",
      attributes: {
        d: "M5 8h6",
        stroke: "currentColor",
        "stroke-linecap": "round",
        "stroke-width": "1.5",
      },
    },
  ],
  backlog: [dashed],
  todo: [ring],
  in_progress: [ring, pie(1)],
  testing: [ring, pie(2)],
  needs_review: [ring, pie(3)],
  retro: [ring, disc("3.75")],
  done: [
    disc("7"),
    {
      tag: "path",
      attributes: {
        d: "M4.9 8.2l2.1 2.1 4.1-4.6",
        fill: "none",
        "stroke-linecap": "round",
        "stroke-linejoin": "round",
        "stroke-width": "1.6",
      },
    },
  ],
} satisfies Record<string, readonly Part[]>;

function parts(status: string): readonly Part[] {
  return Object.hasOwn(shapes, status) ? shapes[status as keyof typeof shapes] : shapes.todo;
}

export function issueRing(status: string, checkClass = "stroke-issue-ring-check"): ReactNode {
  return parts(status).map(({ tag: Shape, attributes }) => {
    const props = Object.fromEntries(
      Object.entries(attributes).map(([name, value]) => [
        name.replace(/-([a-z])/gu, (_, letter: string) => letter.toUpperCase()),
        value,
      ])
    );
    return (
      <Shape
        key={attributes["r"] ?? attributes["d"]}
        {...props}
        className={status === "done" && Shape === "path" ? checkClass : undefined}
      />
    );
  });
}

export function appendIssueRing(svg: SVGSVGElement, status: string, checkClass: string): void {
  for (const { tag, attributes } of parts(status)) {
    const drawn = svg.ownerDocument.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [name, value] of Object.entries(attributes)) drawn.setAttribute(name, value);
    if (status === "done" && tag === "path") drawn.setAttribute("class", checkClass);
    svg.append(drawn);
  }
}
