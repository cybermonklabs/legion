# The fixture bun_output targets' command (bazel/bun/testdata/BUILD.bazel): writes how many
# arguments it got before its output directory, its last argument, and then each of them, one a
# line, to <output>/args.
out=${*: -1}
printf '%s\n' "$(($# - 1))" "${@:1:$#-1}" >"$out/args"
