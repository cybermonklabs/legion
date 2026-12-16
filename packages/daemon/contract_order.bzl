"""The contract-order stamp of a build whose action key holds no commit.

A build links LEGION_CONTRACT_ORDER into legion as api.contractOrder (worker.Dockerfile's go
stage), and the daemon numbers each contract entry by its rank in it. A release links main's merge
order, which scripts/daemon-contract-order.sh reads from git history. contract_order_stamp writes
the stamp of the entries it is given in id order instead: `v1:`, then their ids comma-separated,
then a newline. The daemon takes any order of exactly the entries it was built with and refuses
any other set (packages/daemon/internal/api/contracts.go, entryOrder), so a build with this stamp
checks the entry set a release checks, and reads no history. The stamp is made from the entries'
names alone, so an edit inside an entry leaves it unchanged.
"""

_PREFIX = "contract_"
_SUFFIX = ".go"
_DIGITS = "0123456789"
_SLUG = "abcdefghijklmnopqrstuvwxyz0123456789"

def _only(text, chars):
    for c in text.elems():
        if c not in chars:
            return False
    return True

def _entry_id(name):
    """The id of the entry file `name`, or None when it is no contract_<id>_<slug>.go."""
    if not name.startswith(_PREFIX) or not name.endswith(_SUFFIX):
        return None
    id, underscore, slug = name[len(_PREFIX):-len(_SUFFIX)].partition("_")
    if not underscore or len(id) != 14 or not _only(id, _DIGITS):
        return None
    for word in slug.split("-"):
        if not word or not _only(word, _SLUG):
            return None
    return id

def _contract_order_stamp_impl(ctx):
    ids = {}
    for file in ctx.files.entries:
        id = _entry_id(file.basename)
        if id == None:
            fail("%s is no contract entry: an entry is contract_<id>_<slug>.go, <id> 14 digits and <slug> [a-z0-9]+(-[a-z0-9]+)*, the form scripts/daemon-contract-order.sh reads; rename it to that form, or give it a name that does not start %s" % (file.short_path, _PREFIX))
        if id in ids:
            fail("%s and %s are two entries of the id %s: a stamp's id names one entry" % (ids[id], file.short_path, id))
        ids[id] = file.short_path
    stamp = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.write(output = stamp, content = "v1:" + ",".join(sorted(ids)) + "\n")
    return [DefaultInfo(files = depset([stamp]))]

contract_order_stamp = rule(
    implementation = _contract_order_stamp_impl,
    doc = "Writes <name>.txt, the contract-order stamp of the given entries in id order.",
    attrs = {
        "entries": attr.label_list(
            allow_files = [_SUFFIX],
            mandatory = True,
            doc = "The contract entries, each a file contract_<id>_<slug>.go.",
        ),
    },
)
