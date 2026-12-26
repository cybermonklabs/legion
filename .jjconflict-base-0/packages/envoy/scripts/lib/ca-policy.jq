{names: ([(.kinds[]?.hosts[]?), (.profiles[]?.proxy | objects | .hosts[]?)] | map(sub("^\\*\\."; "")) | unique)}
