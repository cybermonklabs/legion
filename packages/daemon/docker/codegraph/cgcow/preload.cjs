const { join } = require("node:path");
const { DatabaseSync } = require("node:sqlite");

const loader = new DatabaseSync(":memory:", { allowExtension: true });
try {
  loader.loadExtension(join(__dirname, "cgcow.so"));
} finally {
  loader.close();
}
