import type { FiledDocument, Issue, SeedFolder } from "../world";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

const LONG_SLUG = `${"rollout-evidence-".repeat(64)}final`;

function filed(
  id: number,
  kind: FiledDocument["kind"],
  name: string,
  size: number,
  updatedAt: string
): FiledDocument {
  return {
    id: `019a2c01-0000-7000-8000-0000000f${String(id).padStart(4, "0")}`,
    kind,
    name,
    size,
    slug: name.toLowerCase().replace(/[^a-z0-9]+/gu, "-"),
    updatedAt,
  };
}

const DOCUMENTS = [
  filed(1, "doc", "Interview notes: Alice", 4_200, "2026-12-30T10:00:00Z"),
  filed(2, "doc", "Interview notes: Bob", 3_900, "2026-12-30T11:00:00Z"),
  filed(3, "doc", "Interview notes: Carol", 5_100, "2026-12-29T09:00:00Z"),
  filed(4, "doc", "Design brief", 8_800, "2026-12-31T15:00:00Z"),
  filed(5, "image", "Home screen.png", 182_000, "2026-12-31T16:00:00Z"),
  filed(6, "image", "Settings screen.png", 164_000, "2026-12-31T16:30:00Z"),
  filed(7, "file", "Usage metrics.csv", 96_000, "2026-12-28T08:00:00Z"),
  filed(8, "file", "Server logs 2026-12.tar.gz", 12_400_000, "2026-12-27T08:00:00Z"),
  filed(9, "doc", "Rollout plan", 6_300, "2027-01-01T09:00:00Z"),
  filed(10, "doc", "Retro", 2_100, "2027-01-01T12:00:00Z"),
  { ...filed(11, "doc", "Rollout evidence", 1_500, "2026-12-26T08:00:00Z"), slug: LONG_SLUG },
] as const;

const idOf = (index: number) => DOCUMENTS[index]?.id ?? "";

const FOLDERS: readonly SeedFolder[] = [
  {
    documents: [idOf(6)],
    id: "019a2c01-0000-7000-8000-0000000fa001",
    name: "Research",
    parent: null,
  },
  {
    documents: [],
    id: "019a2c01-0000-7000-8000-0000000fa002",
    name: "Interviews",
    parent: "019a2c01-0000-7000-8000-0000000fa001",
  },
  {
    documents: [idOf(0), idOf(1), idOf(2)],
    id: "019a2c01-0000-7000-8000-0000000fa003",
    name: "December 2026",
    parent: "019a2c01-0000-7000-8000-0000000fa002",
  },
  {
    documents: [idOf(3)],
    id: "019a2c01-0000-7000-8000-0000000fa004",
    name: "Designs",
    parent: null,
  },
  {
    documents: [idOf(4), idOf(5)],
    id: "019a2c01-0000-7000-8000-0000000fa005",
    name: "Screens",
    parent: "019a2c01-0000-7000-8000-0000000fa004",
  },
  { documents: [], id: "019a2c01-0000-7000-8000-0000000fa006", name: "Archive", parent: null },
];

export const FOLDERS_ISSUE: Issue = {
  filed: DOCUMENTS,
  folders: FOLDERS,
  key: "CORE-20",
  project: "CORE",
  spec: {
    id: "019a2c01-0000-7000-8000-00000000d020",
    text: "# Settings redesign\n\n- [ ] Ship the new settings screen\n",
  },
  title: "Settings redesign",
};

export function foldersScenario(): Scenario {
  const shell = shellScenario();
  return {
    ...shell,
    description: "an issue whose Artifacts tab holds nested folders of documents, files and images",
    start: "/issues/CORE-20/artifacts",
    world: { ...shell.world, issues: [...shell.world.issues, FOLDERS_ISSUE] },
  };
}
