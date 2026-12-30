// A registry of two packages: parent, and optional, which it takes as an optional dependency.
// It writes its address to ./url, and answers 503 for optional's archive while ./down exists.
import { existsSync } from "node:fs";

const { platform, arch } = process;
const manifests = {
  parent: { name: "parent", version: "1.0.0", optionalDependencies: { optional: "1.0.0" } },
  optional: { name: "optional", version: "1.0.0", os: [platform], cpu: [arch] },
};
const archives = {};
for (const [name, manifest] of Object.entries(manifests)) {
  archives[name] = await new Bun.Archive(
    { "package/package.json": JSON.stringify(manifest) },
    { compress: "gzip" }
  ).blob();
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  fetch(request) {
    const [name, file] = new URL(request.url).pathname.slice(1).split("/");
    if (file) {
      if (name === "optional" && existsSync("down")) return new Response("", { status: 503 });
      return new Response(archives[name]);
    }
    const dist = { tarball: `${server.url}${name}/archive.tgz` };
    return Response.json({
      name,
      "dist-tags": { latest: "1.0.0" },
      versions: { "1.0.0": { ...manifests[name], dist } },
    });
  },
});
await Bun.write("url", String(server.url));
