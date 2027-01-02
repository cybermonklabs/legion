// A registry of two packages: parent, and optional, which it takes as an optional dependency.
// It serves one registry for each directory it is given, or for the current one: each writes its
// address to <directory>/url and each path it is asked for to <directory>/hits, answers 503 for
// optional's archive while <directory>/down exists, and serves archives that do not match their
// integrity while <directory>/wrong exists. All of them serve the same archives, at npm's paths,
// and answer 404 for any other path.
import { appendFileSync, existsSync } from "node:fs";

const { platform, arch } = process;
const manifests = {
  parent: { name: "parent", version: "1.0.0", optionalDependencies: { optional: "1.0.0" } },
  optional: { name: "optional", version: "1.0.0", os: [platform], cpu: [arch] },
};
const pack = (manifest) =>
  new Bun.Archive(
    { "package/package.json": JSON.stringify(manifest) },
    { compress: "gzip" }
  ).bytes();
const archives = {};
const wrong = {};
for (const [name, manifest] of Object.entries(manifests)) {
  archives[name] = await pack(manifest);
  wrong[name] = await pack({ ...manifest, description: "not the locked archive" });
}
const integrity = (name) =>
  `sha512-${new Bun.CryptoHasher("sha512").update(archives[name]).digest("base64")}`;

for (const directory of process.argv.length > 2 ? process.argv.slice(2) : ["."]) {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const { pathname } = new URL(request.url);
      appendFileSync(`${directory}/hits`, `${pathname}\n`);
      const [name, ...rest] = pathname.slice(1).split("/");
      if (!Object.hasOwn(manifests, name)) {
        return new Response("", { status: 404 });
      }
      if (rest.length) {
        if (rest.join("/") !== `-/${name}-1.0.0.tgz`) {
          return new Response("", { status: 404 });
        }
        if (name === "optional" && existsSync(`${directory}/down`)) {
          return new Response("", { status: 503 });
        }
        return new Response((existsSync(`${directory}/wrong`) ? wrong : archives)[name]);
      }
      const dist = {
        tarball: `${server.url}${name}/-/${name}-1.0.0.tgz`,
        integrity: integrity(name),
      };
      return Response.json({
        name,
        "dist-tags": { latest: "1.0.0" },
        versions: { "1.0.0": { ...manifests[name], dist } },
      });
    },
  });
  await Bun.write(`${directory}/url`, String(server.url));
}
