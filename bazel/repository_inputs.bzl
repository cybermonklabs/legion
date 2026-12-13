REPOSITORY_INPUTS = {}

def repository_inputs(name):
    native.filegroup(
        name = name,
        srcs = [],
        tags = ["repository-inputs"],
    )
