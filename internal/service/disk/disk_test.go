package disk

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/darknessnerd/filebot-webui/internal/domain"
)

func TestParseMounts(t *testing.T) {
	roots := []domain.MediaRoot{{Label: "movies", Path: "/media/movies"}, {Label: "tv", Path: "/media/tv"}}
	got := ParseMounts(" dl=/data/downloads , /mnt/backup ,, =, dup=/media/tv", roots)
	assert.Equal(t, []Mount{
		{Label: "movies", Path: "/media/movies"},
		{Label: "tv", Path: "/media/tv"},
		{Label: "dl", Path: "/data/downloads"},
		{Label: "backup", Path: "/mnt/backup"},
	}, got)
}

func TestUsage(t *testing.T) {
	svc := New([]Mount{{Label: "tmp", Path: t.TempDir()}})
	got, err := svc.Usage(context.Background())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "tmp", got[0].Label)
	assert.Greater(t, got[0].Total, int64(0))
	assert.GreaterOrEqual(t, got[0].UsedPercent, 0)
	assert.LessOrEqual(t, got[0].UsedPercent, 100)
}

func TestUsage_SkipsBadMountAndErrorsWhenAllBad(t *testing.T) {
	ok := Mount{Label: "ok", Path: t.TempDir()}
	bad := Mount{Label: "bad", Path: "/nonexistent/path/xyz"}

	got, err := New([]Mount{bad, ok}).Usage(context.Background())
	require.NoError(t, err)
	assert.Len(t, got, 1)

	_, err = New([]Mount{bad}).Usage(context.Background())
	assert.Error(t, err)
}
