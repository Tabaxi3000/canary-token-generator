// seed.go

package generators

// SeededSequence is a small deterministic PRNG (splitmix64) used to make
// per-token artifacts reproducibly unique for detection resistance. Seeding it
// with a token's ArtifactSeed lets generators vary their output per token while
// remaining reproducible. It is deliberately NOT cryptographic — never use it
// for secrets or token IDs.
type SeededSequence struct {
	state uint64
}

// NewSeededSequence returns a SeededSequence for the given seed. A nil seed
// yields nil, which callers treat as "uniform" (legacy, un-randomised output).
func NewSeededSequence(seed *int64) *SeededSequence {
	if seed == nil {
		return nil
	}
	return &SeededSequence{state: uint64(*seed)}
}

// Next advances the sequence and returns the next 64-bit value.
func (s *SeededSequence) Next() uint64 {
	s.state += 0x9E3779B97F4A7C15
	z := s.state
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

// Intn returns a deterministic value in [0, n). It returns 0 when n <= 0.
func (s *SeededSequence) Intn(n int) int {
	if n <= 0 {
		return 0
	}
	return int(s.Next() % uint64(n))
}

// Pick returns choices[i] for a deterministic i, or fallback when the sequence
// is nil (uniform mode) or choices is empty.
func (s *SeededSequence) Pick(choices []string, fallback string) string {
	if s == nil || len(choices) == 0 {
		return fallback
	}
	return choices[s.Intn(len(choices))]
}
