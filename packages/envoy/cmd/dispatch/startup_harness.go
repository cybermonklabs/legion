package main

func (state *startupState) closeHarnessReader() {
	if state.harnessReader != nil {
		state.harnessReader.Close()
		state.harnessReader = nil
	}
}
