filegroup(
    name = "files",
    srcs = glob(
        ["**"],
        exclude = [
            "BUILD.bazel",
            "REPO.bazel",
            "WORKSPACE",
        ],
    ),
    visibility = ["//visibility:public"],
)

filegroup(
    name = "record",
    srcs = glob(["*.dist-info/RECORD"]),
    visibility = ["//visibility:public"],
)
