package fixture

func answer() int { return 42 }

// Answer returns the answer.
func Answer() int { return answer() }
