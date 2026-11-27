package domain

// MediaRoot is a labelled output root that FileBot jobs may write into.
type MediaRoot struct {
	Label string
	Path  string
}
