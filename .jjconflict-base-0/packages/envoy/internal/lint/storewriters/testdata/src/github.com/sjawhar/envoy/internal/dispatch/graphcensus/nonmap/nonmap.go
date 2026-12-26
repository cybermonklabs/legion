package nonmap

func WriteFunctions() []string { return []string{"Write"} }

func StoreWriteCallSites() struct{} {
	return struct{}{} // want `^storewriters: StoreWriteCallSites must return a map\[string\]string literal so the rule can read the drivers it names$`
}
