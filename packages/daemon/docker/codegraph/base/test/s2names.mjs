// The member names that s2's Go reader accepts in each store record (cybermonklabs/legion
// packages/envoy/internal/codegraphbases/model.go and record_json.go at 1f9ea982): its decoder refuses any other
// member, so a record this tool writes must use only these. Inside the manifest's engine s2 accepts any member.
const RECORDS = {
  index: { engine: "engine", entries: ["entry"], withdrawn: [null], retired: ["retired"] },
  engine: { hash: null, release: null, settings: "*" },
  entry: {
    repositoryId: null,
    generation: null,
    parent: null,
    commit: null,
    tree: null,
    created: null,
    publishedAt: null,
    run: null,
    runSequence: null,
    kind: null,
    manifest: "object",
    database: "object",
    raw: "digest",
    withdrawn: null,
  },
  object: { object: null, objectGeneration: null, size: null, sha256: null },
  digest: { size: null, sha256: null },
  retired: { generation: null, runSequence: null, leftAt: null },
  manifest: {
    repo: null,
    repositoryId: null,
    generation: null,
    parent: null,
    commit: null,
    tree: null,
    engine: "*",
    resolutionInputs: "*",
    files: ["file"],
    extractionInputs: "*",
    extractionContextDigest: null,
  },
  file: { path: null, blob: null, size: null, contentHash: null, language: null },
  sources: { revision: null, sources: ["source"] },
  source: { repositoryId: null, repo: null, defaultBranch: null },
};

// The members of value that s2's reader of kind would refuse, as JSON pointers; [] when it accepts them all.
export function unknownMembers(kind, value, at = "") {
  const shape = RECORDS[kind];
  if (value === null || typeof value !== "object" || Array.isArray(value)) return [];
  const bad = [];
  for (const [name, child] of Object.entries(value)) {
    if (!(name in shape)) {
      bad.push(`${at}/${name}`);
      continue;
    }
    const type = shape[name];
    if (type === "*" || type === null) continue;
    if (Array.isArray(type)) {
      if (type[0] && Array.isArray(child)) {
        for (const [i, item] of child.entries())
          bad.push(...unknownMembers(type[0], item, `${at}/${name}/${i}`));
      }
    } else {
      bad.push(...unknownMembers(type, child, `${at}/${name}`));
    }
  }
  return bad;
}
