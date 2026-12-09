package filebot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/darknessnerd/filebot-webui/internal/domain"
	"github.com/darknessnerd/filebot-webui/internal/logger"
)

var (
	yearPattern = regexp.MustCompile(`\b(19|20)\d{2}\b`)
	// Matches (YYYY), (YYYY-YYYY), or (YYYY-YY) year ranges.
	// Must be applied BEFORE sep normalization while the dash is still intact.
	yearInParenPattern  = regexp.MustCompile(`\((19|20)\d{2}(?:[-/]\d{2,4})?\)`)
	episodePattern      = regexp.MustCompile(`(?i)(?:s(\d{1,2})[.\s]?e(\d{1,3})(?:[-]?e(\d{1,3}))?|(\d{1,2})x(\d{1,3}))`)
	animeEpisodePattern = regexp.MustCompile(`(?i)\b(?:e|ep)\s*0*(\d{1,3})(?:\s*[-_]\s*0*(\d{1,3}))?\b`)
	// "- 01", "- 001" bare episode after dash separator (SubsPlease/Erai-raws style).
	animeBareEpPattern = regexp.MustCompile(`(?:^|[\s._-])-\s*0*(\d{1,3})(?:\s*-\s*0*(\d{1,3}))?(?:\s|$|\.)`)
	// "#01" / "#001"
	// Dot/space-delimited bare number after the title, e.g. "Title.01.Episode.Name.mkv".
	// Last-resort fallback: tried after every explicit marker.
	animeDottedEpPattern = regexp.MustCompile(`[._ ]0*(\d{1,3})[._ ]`)
	animeHashEpPattern   = regexp.MustCompile(`#0*(\d{1,3})(?:\s*-\s*0*(\d{1,3}))?`)
	// "Part 1" / "Part I" (OVA style)
	animePartPattern = regexp.MustCompile(`(?i)\bpart\s+([IVXLC]+|\d{1,2})\b`)
	// "OVA 1" / "OVA1" / "SP 1" / "SP1" / "Special 1"
	animeSpecialEpPattern    = regexp.MustCompile(`(?i)\b(?:ova|sp|special)\s*0*(\d{1,2})\b`)
	animeProgressPattern     = regexp.MustCompile(`\[(\d{1,3})(?:\s*-\s*(\d{1,3}))?\s*(?:/|-)\s*(\d{1,3}|XX)\]`)
	animeSeasonPattern       = regexp.MustCompile(`(?i)\b(?:stagione|season)\s*(\d{1,2})\b`)
	animeSingleSeasonPattern = regexp.MustCompile(`(?i)\bstagione\s+unica\b`)
	// Italian "Stagione N" or "Stagioni N M" (after sep, range becomes space-separated digits).
	stagionPattern = regexp.MustCompile(`(?i)\bstagion[ie](?:\s+\d+)*\b`)
	// Italian "Edizione N".
	edizionPattern = regexp.MustCompile(`(?i)\bedizione(?:\s+\d+)*\b`)
	// Standalone season marker without episode, e.g. "S03" (without E).
	seasonOnlyPattern = regexp.MustCompile(`(?i)\bs\d{1,2}\b`)
	// Unclosed paren group at end of string, left after year truncation
	// e.g. "(Fuori orario," or "(27/12/" from air-date parens.
	orphanParenPattern = regexp.MustCompile(`\([^)]*$`)
	noisePattern       = regexp.MustCompile(`(?i)\b(?:1080p|720p|2160p|480p|4k|sd|imax|dovi|hdr10|hdr|bluray|blu[\s.-]?ray|webrip|web[\s.-]?dl|brrip|hdrip|bdmux|bdrip|bdremux|remux|dvdrip|dvd|hdtv|repack|proper|extended|uncut|unrated|fanedit|versione integrale|x264|x265|h264|h265|h262|hevc|av1|aac|ac3|eac3|e[\s-]?ac3|dts|dolby|opus|flac|pcm|multisub|subs?|nuita|nueng|sample|miniserie|hardsub|multilang|10bit|dsnp|amzn|nflx|hmax|pcok|atvp|crkl|ddp\d*)\b`)
	// Release group: "-Tag" at the very end of the raw filename (before sep normalization),
	// e.g. "H264-TheBlackKing" or "Sub.Ita-MIRCrew". Applied pre-sep so the hyphen is intact.
	releaseGroupPattern = regexp.MustCompile(`-[A-Za-z0-9]+$`)
	// Group tag glued to a codec/lang/sub token, possibly dotted: "Subs-Sylar.T7ST".
	dottedGroupPattern = regexp.MustCompile(`(?i)\b(subs?|ac3|eac3|aac|dts|flac|x264|x265|h264|h265|hevc|jap|jpn|ita|eng)-[A-Za-z0-9]+(?:\.[A-Za-z0-9]+)+$`)
	// Trailing episode range on pack folders: " 01-20".
	trailingRangePattern = regexp.MustCompile(`\s+\d{1,3}\s*-\s*\d{1,3}$`)
	langPattern          = regexp.MustCompile(`(?i)\b(?:ita|eng|jap|spa|fre|ger|rus|jpn|kor|por|ara|fil|dut|swe|dan|nor|fin|tur|hin|slo|cze|pol|hun)\b`)
	// Must run BEFORE filepath.Ext and before sep: "5.1" in a non-file string would otherwise be
	// detected as the file extension ".1 …" by filepath.Ext.
	audioChannelPattern = regexp.MustCompile(`\b\d+\.\d+\b`)
	bracketPattern      = regexp.MustCompile(`\[[^\]]*\]`)
	parenPattern        = regexp.MustCompile(`\([^)]*\)`)
	// Include "+" so "Rhythm + Flow" becomes "Rhythm Flow" rather than "Rhythm + Flow".
	sepPattern = regexp.MustCompile(`[._+\-]+`)
)

var videoExtensions = map[string]bool{
	".mkv": true, ".mp4": true, ".avi": true, ".m4v": true, ".mov": true, ".wmv": true,
}

var subtitleExtensions = map[string]bool{
	".srt": true, ".ass": true, ".sub": true, ".vtt": true, ".ssa": true,
}

type movieResolver interface {
	SearchMovie(ctx context.Context, query string, year int) (*domain.MovieMatch, error)
}

type tvResolver interface {
	SearchTV(ctx context.Context, query string, year int) (*domain.TVMatch, error)
}

type InternalEngine struct {
	resolver MetadataResolver
	log      logger.Logger
}

func NewInternal(mediaRoot string, resolver MetadataResolver, log logger.Logger) *Service {
	return New(mediaRoot, NewInternalEngine(resolver, log), log)
}

// NewInternalMulti is NewInternal for several allowed output roots.
func NewInternalMulti(mediaRoots []string, resolver MetadataResolver, log logger.Logger) *Service {
	return NewMulti(mediaRoots, NewInternalEngine(resolver, log), log)
}

func NewInternalEngine(resolver MetadataResolver, log logger.Logger) *InternalEngine {
	return &InternalEngine{resolver: resolver, log: log}
}

func (e *InternalEngine) Execute(ctx context.Context, job domain.FileBotJob) (domain.FileBotResult, error) {
	if job.Filter != "" {
		return domain.FileBotResult{Errors: []string{"native engine does not support --filter yet"}}, fmt.Errorf("%w: native engine does not support --filter yet", domain.ErrInvalidArg)
	}
	e.log.Debug().
		Strs("source_paths", job.SourcePaths).
		Str("db", job.DB).
		Str("action", string(job.Action)).
		Str("conflict", job.Conflict).
		Str("output", job.Output).
		Bool("recursive", job.Recursive).
		Bool("dry_run", job.Action == domain.ActionTest).
		Msg("internal engine: executing job")

	files, err := collectVideoFiles(job.SourcePaths, job.Recursive, job.Action == domain.ActionTest)
	if err != nil {
		return domain.FileBotResult{Errors: []string{err.Error()}}, fmt.Errorf("%w: %v", domain.ErrFileBotFailed, err)
	}
	// Auto-recurse: if non-recursive walk found fewer files than a full recursive walk
	// would find, and the source is a directory, retry recursively.
	// Covers S1/S2/… season subfolders inside a torrent root without requiring the user
	// to tick the recursive checkbox.
	if !job.Recursive && job.Action != domain.ActionTest && hasVideoSubdirs(job.SourcePaths) {
		allFiles, rerr := collectVideoFiles(job.SourcePaths, true, false)
		if rerr == nil && len(allFiles) > len(files) {
			e.log.Info().Strs("source_paths", job.SourcePaths).Int("files_found", len(allFiles)).Msg("internal engine: auto-recurse activated (season subfolders detected)")
			files = allFiles
		}
	}
	if len(files) == 0 {
		err := fmt.Errorf("no video files found in selected source paths")
		return domain.FileBotResult{Errors: []string{err.Error()}}, fmt.Errorf("%w: %v", domain.ErrFileBotFailed, err)
	}

	e.log.Debug().Strs("files", files).Int("count", len(files)).Msg("internal engine: collected video files")

	switch job.DB {
	case "TheMovieDB":
		return e.executeMovies(ctx, job, files)
	case "TheMovieDB::TV":
		return e.executeTV(ctx, job, files)
	case "AniDB":
		return e.executeAnime(ctx, job, files)
	default:
		return domain.FileBotResult{Errors: []string{"native engine supports TheMovieDB, TheMovieDB::TV, and AniDB only"}}, fmt.Errorf("%w: native engine supports TheMovieDB, TheMovieDB::TV, and AniDB only", domain.ErrInvalidArg)
	}
}

func (e *InternalEngine) executeMovies(ctx context.Context, job domain.FileBotJob, files []string) (domain.FileBotResult, error) {
	cache := map[string]*domain.MovieMatch{}
	var result domain.FileBotResult

	for _, source := range files {
		q, y := deriveQueryForFile(job.Query, source, false)
		key := fmt.Sprintf("%s|%d", q, y)

		match, ok := cache[key]
		if !ok {
			e.log.Debug().Str("query", q).Int("year", y).Msg("internal engine: movie query derived")
			var err error
			match, err = e.resolver.SearchMovie(ctx, q, y)
			if err != nil {
				appendResult(&result, "", fmt.Errorf("no match for %s: %w", filepath.Base(source), err))
				continue
			}
			e.log.Debug().Str("title", match.Title).Int("year", match.Year).Int("tmdb_id", match.ID).Msg("internal engine: movie match found")
			cache[key] = match
		}

		title := sanitizeName(match.Title)
		folderName := title
		if match.Year > 0 {
			folderName = fmt.Sprintf("%s (%d)", title, match.Year)
		}

		target := filepath.Join(job.Output, "Movies", folderName, title+filepath.Ext(source))
		e.log.Debug().Str("source", source).Str("target", target).Str("action", string(job.Action)).Msg("internal engine: applying action")
		msg, err := applyAction(job.Action, job.Conflict, source, target)
		appendResult(&result, msg, err)

		if job.Action != domain.ActionTest {
			for _, sub := range findCompanionSubtitles(source, e.log) {
				subTarget := subtitleTargetName(target, source, sub)
				e.log.Debug().Str("sub", sub).Str("target", subTarget).Msg("internal engine: moving subtitle")
				msg, err := applyAction(job.Action, job.Conflict, sub, subTarget)
				appendResult(&result, msg, err)
			}
		}
	}

	result.RawOutput = strings.Join(append(result.Successes, result.Errors...), "\n")
	if len(result.Errors) > 0 {
		return result, fmt.Errorf("%w: movie operations failed", domain.ErrFileBotFailed)
	}
	return result, nil
}

func (e *InternalEngine) executeTV(ctx context.Context, job domain.FileBotJob, files []string) (domain.FileBotResult, error) {
	cache := map[string]*domain.TVMatch{}
	var result domain.FileBotResult

	for _, source := range files {
		q, y := deriveQueryForFile(job.Query, source, true)
		key := fmt.Sprintf("%s|%d", q, y)

		match, ok := cache[key]
		if !ok {
			e.log.Debug().Str("query", q).Int("year", y).Msg("internal engine: tv query derived")
			var err error
			match, err = e.resolver.SearchTV(ctx, q, y)
			if err != nil {
				appendResult(&result, "", fmt.Errorf("no match for %s: %w", filepath.Base(source), err))
				continue
			}
			e.log.Debug().Str("name", match.Name).Int("year", match.Year).Int("tmdb_id", match.ID).Msg("internal engine: tv match found")
			cache[key] = match
		}

		season, firstEp, lastEp, err := extractEpisode(source)
		if err != nil {
			appendResult(&result, "", err)
			continue
		}

		showName := sanitizeName(match.Name)
		epLabel := fmt.Sprintf("S%02dE%02d", season, firstEp)
		if lastEp > 0 && lastEp != firstEp {
			epLabel = fmt.Sprintf("S%02dE%02d-E%02d", season, firstEp, lastEp)
		}

		target := filepath.Join(
			job.Output, "TV", showName,
			fmt.Sprintf("Season %d", season),
			fmt.Sprintf("%s - %s%s", showName, epLabel, filepath.Ext(source)),
		)
		e.log.Debug().Str("source", source).Str("target", target).Int("season", season).Int("first_ep", firstEp).Int("last_ep", lastEp).Str("action", string(job.Action)).Msg("internal engine: applying action")
		msg, err := applyAction(job.Action, job.Conflict, source, target)
		appendResult(&result, msg, err)

		if job.Action != domain.ActionTest {
			for _, sub := range findCompanionSubtitles(source, e.log) {
				subTarget := subtitleTargetName(target, source, sub)
				e.log.Debug().Str("sub", sub).Str("target", subTarget).Msg("internal engine: moving subtitle")
				msg, err := applyAction(job.Action, job.Conflict, sub, subTarget)
				appendResult(&result, msg, err)
			}
		}
	}

	result.RawOutput = strings.Join(append(result.Successes, result.Errors...), "\n")
	if len(result.Errors) > 0 {
		return result, fmt.Errorf("%w: tv operations failed", domain.ErrFileBotFailed)
	}
	return result, nil
}

func (e *InternalEngine) executeAnime(ctx context.Context, job domain.FileBotJob, files []string) (domain.FileBotResult, error) {
	var (
		match *domain.AnimeMatch
		err   error
	)
	aid, aidErr := parseAniDBAID(job.Query)
	if aidErr == nil {
		match, err = e.resolver.SearchAnimeByAID(ctx, aid)
		if err != nil {
			return domain.FileBotResult{Errors: []string{fmt.Sprintf("AniDB lookup failed for aid=%d: %v", aid, err)}}, fmt.Errorf("%w: anidb lookup failed: %v", domain.ErrFileBotFailed, err)
		}
		e.log.Debug().Int("aid", aid).Str("title", match.Title).Int("year", match.Year).Int("anidb_id", match.ID).Msg("internal engine: anime match found by aid")
	} else {
		// Query cascade: torrent root → first-level subdir → first episode file.
		// Episode filenames often normalize to "" (group tags + number only).
		// Season subdirs (S1, S2) also normalize to "". The torrent root folder
		// name is the most reliable source (e.g. "Lo stregone Orphen (1998-2000)").
		queryFallback := bestQuerySource(job.SourcePaths[0], files[0])
		query, year := deriveQueryForFile(job.Query, queryFallback, true)
		match, err = e.resolver.SearchAnime(ctx, query, year)
		if err != nil {
			errMsg := fmt.Sprintf("AniDB title lookup failed for %q: %v", query, err)
			lowerErr := strings.ToLower(err.Error())
			if strings.Contains(lowerErr, "ambiguous") || strings.Contains(lowerErr, "no aid found") {
				errMsg += ". Try --q aid:<id> (example: aid:1)"
			}
			return domain.FileBotResult{Errors: []string{errMsg}}, fmt.Errorf("%w: anidb title lookup failed: %v", domain.ErrFileBotFailed, err)
		}
		e.log.Debug().Str("query", query).Int("year", year).Str("title", match.Title).Int("anidb_id", match.ID).Msg("internal engine: anime match found by title")
	}

	var result domain.FileBotResult

	for _, source := range files {

		season, firstEp, lastEp, err := extractAnimeEpisode(source)
		if err != nil {
			appendResult(&result, "", err)
			continue
		}

		animeName := sanitizeName(match.Title)
		epLabel := fmt.Sprintf("S%02dE%02d", season, firstEp)
		if lastEp > 0 && lastEp != firstEp {
			epLabel = fmt.Sprintf("S%02dE%02d-E%02d", season, firstEp, lastEp)
		}

		target := filepath.Join(
			job.Output, "Anime", animeName,
			fmt.Sprintf("Season %d", season),
			fmt.Sprintf("%s - %s%s", animeName, epLabel, filepath.Ext(source)),
		)
		e.log.Debug().Str("source", source).Str("target", target).Int("season", season).Int("first_ep", firstEp).Int("last_ep", lastEp).Str("action", string(job.Action)).Msg("internal engine: applying anime action")
		msg, err := applyAction(job.Action, job.Conflict, source, target)
		appendResult(&result, msg, err)

		if job.Action != domain.ActionTest {
			for _, sub := range findCompanionSubtitles(source, e.log) {
				subTarget := subtitleTargetName(target, source, sub)
				e.log.Debug().Str("sub", sub).Str("target", subTarget).Msg("internal engine: moving anime subtitle")
				msg, err := applyAction(job.Action, job.Conflict, sub, subTarget)
				appendResult(&result, msg, err)
			}
		}
	}

	result.RawOutput = strings.Join(append(result.Successes, result.Errors...), "\n")
	if len(result.Errors) > 0 {
		return result, fmt.Errorf("%w: anime operations failed", domain.ErrFileBotFailed)
	}
	return result, nil
}

func parseAniDBAID(query string) (int, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return 0, fmt.Errorf("missing aid")
	}
	lower := strings.ToLower(q)
	for _, prefix := range []string{"anidb:", "anidb=", "aid:", "aid="} {
		if strings.HasPrefix(lower, prefix) {
			q = strings.TrimSpace(q[len(prefix):])
			break
		}
	}
	aid, err := strconv.Atoi(q)
	if err != nil || aid <= 0 {
		return 0, fmt.Errorf("invalid aid")
	}
	return aid, nil
}

func collectVideoFiles(sourcePaths []string, recursive bool, dryRun bool) ([]string, error) {
	var files []string
	for _, source := range sourcePaths {
		if dryRun {
			// For dry-run: if path exists on disk, walk it normally so real episode files are
			// discovered (e.g. a season folder with individual episode .mkv files).
			// Only synthesize a virtual path when the source doesn't exist on disk.
			if info, err := os.Stat(source); err == nil {
				if !info.IsDir() {
					if isVideoFile(source) {
						files = append(files, source)
					}
					continue
				}
				// real directory — walk it
				_ = filepath.WalkDir(source, func(path string, d fs.DirEntry, walkErr error) error {
					if walkErr != nil || d.IsDir() {
						return nil
					}
					if isVideoFile(path) {
						files = append(files, path)
					}
					return nil
				})
				continue
			}
			// path not on disk — virtual/dev-mode path
			if isVideoFile(source) {
				files = append(files, source)
			} else {
				files = append(files, source+".mkv")
			}
			continue
		}
		info, err := os.Stat(source)
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", source, err)
		}
		if !info.IsDir() {
			if isVideoFile(source) {
				files = append(files, source)
			}
			continue
		}

		err = filepath.WalkDir(source, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if path != source && !recursive {
					return filepath.SkipDir
				}
				return nil
			}
			if isVideoFile(path) {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walk %s: %w", source, err)
		}
	}
	return files, nil
}

// hasVideoSubdirs returns true if any source path is a directory that contains
// at least one immediate subdirectory which itself contains video files.
func hasVideoSubdirs(sourcePaths []string) bool {
	for _, src := range sourcePaths {
		info, err := os.Stat(src)
		if err != nil || !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			subs, err := os.ReadDir(filepath.Join(src, e.Name()))
			if err != nil {
				continue
			}
			for _, s := range subs {
				if !s.IsDir() && isVideoFile(s.Name()) {
					return true
				}
			}
		}
	}
	return false
}

// bestQuerySource returns the most informative path to derive a search query from.
// Cascade: torrent root → first-level subdir of the first episode file → episode file itself.
func bestQuerySource(sourcePath, firstFile string) string {
	candidates := []string{
		sourcePath,
		filepath.Dir(firstFile), // immediate parent of episode (e.g. S1/)
		firstFile,
	}
	for _, c := range candidates {
		if q, _ := normalizeQuery(filepath.Base(c), true); q != "" {
			return c
		}
	}
	return firstFile
}

func deriveQueryForFile(jobQuery, fileFallback string, isTV bool) (string, int) {
	if jobQuery != "" {
		q, y := normalizeQuery(jobQuery, isTV)
		if q != "" {
			return q, y
		}
	}
	q, y := normalizeQuery(filepath.Base(fileFallback), isTV)
	if q != "" {
		return q, y
	}
	// normalizeQuery stripped everything — fall back to bare stem so the caller gets
	// something to search with rather than an empty query error.
	stem := strings.TrimSuffix(filepath.Base(fileFallback), filepath.Ext(fileFallback))
	return strings.TrimSpace(stem), 0
}

func normalizeQuery(raw string, stripEpisode bool) (string, int) {
	// Strip audio channel specs FIRST — before filepath.Ext, which would otherwise
	// treat e.g. "5.1 ITA sub" as extension ".1 ITA sub" on strings without a real ext.
	raw = audioChannelPattern.ReplaceAllString(raw, " ")
	ext := strings.ToLower(filepath.Ext(raw))
	if videoExtensions[ext] || subtitleExtensions[ext] {
		raw = strings.TrimSuffix(raw, filepath.Ext(raw))
	}

	// Strip release group suffix BEFORE sep normalization while the hyphen is intact,
	// e.g. "H264-TheBlackKing" or "Sub.Ita-MIRCrew". Must precede yearInParen so a
	// group tag like "-2026Group" does not confuse the year extractor.
	if stripEpisode {
		raw = trailingRangePattern.ReplaceAllString(raw, "")
	}
	raw = dottedGroupPattern.ReplaceAllString(raw, "$1")
	raw = releaseGroupPattern.ReplaceAllString(raw, "")

	// For TV/anime filenames with a SxxExx code, truncate at the episode code so the
	// episode title (e.g. "Catfish Hunter" in S14E02.Catfish.Hunter.…) is never
	// included in the search query. Year extraction still runs on the truncated string.
	if stripEpisode {
		if loc := episodePattern.FindStringIndex(raw); loc != nil {
			raw = raw[:loc[0]]
		}
	}

	// Prefer year in parentheses "(YYYY)" or range "(YYYY-YYYY)"/"(YYYY-YY)".
	// Must run BEFORE sep normalization while the dash in a year range is still intact.
	// Prevents titles that start with a year-like number (e.g. "2001: A Space Odyssey") from
	// being mis-detected by the bare-year fallback.
	year := 0
	if loc := yearInParenPattern.FindStringIndex(raw); loc != nil {
		// Always take the first 4 digits right after the opening paren (handles ranges too).
		yearText := raw[loc[0]+1 : loc[0]+5]
		if y, err := strconv.Atoi(yearText); err == nil {
			year = y
		}
		raw = strings.TrimRight(raw[:loc[0]], " ")
	}

	raw = sepPattern.ReplaceAllString(raw, " ")

	// Fallback: bare year on sep-normalised string.
	if year == 0 {
		if loc := yearPattern.FindStringIndex(raw); loc != nil {
			yearText := raw[loc[0]:loc[1]]
			if y, err := strconv.Atoi(yearText); err == nil {
				year = y
			}
			raw = strings.TrimRight(raw[:loc[0]], " ([{")
		}
	}

	if stripEpisode {
		raw = episodePattern.ReplaceAllString(raw, " ")
		raw = animeEpisodePattern.ReplaceAllString(raw, " ")
		raw = animeBareEpPattern.ReplaceAllString(raw, " ")
		raw = animeHashEpPattern.ReplaceAllString(raw, " ")
		raw = animePartPattern.ReplaceAllString(raw, " ")
		raw = animeSpecialEpPattern.ReplaceAllString(raw, " ")
		// Italian season / edition markers — "Stagione N", "Stagioni N M", "Edizione N".
		raw = stagionPattern.ReplaceAllString(raw, " ")
		raw = edizionPattern.ReplaceAllString(raw, " ")
		// Standalone season marker without episode number, e.g. "S03".
		raw = seasonOnlyPattern.ReplaceAllString(raw, " ")
	}

	// Strip bracket/paren groups: release tags, alternate titles, etc.
	// orphanParenPattern cleans up unclosed groups left after year truncation,
	// e.g. "(Fuori orario," or "(27/12/" from air-date parens.
	raw = bracketPattern.ReplaceAllString(raw, " ")
	raw = parenPattern.ReplaceAllString(raw, " ")
	raw = orphanParenPattern.ReplaceAllString(raw, " ")
	// Strip language codes and technical noise tokens.
	raw = langPattern.ReplaceAllString(raw, " ")
	raw = noisePattern.ReplaceAllString(raw, " ")

	raw = strings.Join(strings.Fields(raw), " ")
	return strings.TrimSpace(raw), year
}

func extractEpisode(path string) (season, firstEp, lastEp int, err error) {
	base := filepath.Base(path)
	matches := episodePattern.FindStringSubmatch(base)
	if matches == nil {
		return 0, 0, 0, fmt.Errorf("no episode marker found in %s", base)
	}

	// Groups: s(\d{1,2})e(\d{1,2})(?:[-]?e(\d{1,2}))?  OR  (\d{1,2})x(\d{1,2})
	//         1          2           3                        4          5
	var seasonStr, firstStr, lastStr string
	if matches[1] != "" {
		seasonStr, firstStr, lastStr = matches[1], matches[2], matches[3]
	} else {
		seasonStr, firstStr = matches[4], matches[5]
	}

	season, err = strconv.Atoi(seasonStr)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("invalid season in %s", base)
	}
	firstEp, err = strconv.Atoi(firstStr)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("invalid episode in %s", base)
	}
	if lastStr != "" {
		lastEp, err = strconv.Atoi(lastStr)
		if err != nil {
			return 0, 0, 0, fmt.Errorf("invalid last episode in %s", base)
		}
	}
	return season, firstEp, lastEp, nil
}

func extractAnimeEpisode(path string) (season, firstEp, lastEp int, err error) {
	if season, firstEp, lastEp, err = extractEpisode(path); err == nil {
		return season, firstEp, lastEp, nil
	}

	season = deriveAnimeSeason(path)
	base := filepath.Base(path)
	if matches := animeEpisodePattern.FindStringSubmatch(base); matches != nil {
		firstEp, err = strconv.Atoi(matches[1])
		if err != nil {
			return 0, 0, 0, fmt.Errorf("invalid anime episode in %s", base)
		}
		if matches[2] != "" {
			lastEp, err = strconv.Atoi(matches[2])
			if err != nil {
				return 0, 0, 0, fmt.Errorf("invalid anime last episode in %s", base)
			}
		}
		return season, firstEp, lastEp, nil
	}

	if matches := animeProgressPattern.FindStringSubmatch(path); matches != nil {
		firstEp, err = strconv.Atoi(matches[1])
		if err != nil {
			return 0, 0, 0, fmt.Errorf("invalid anime progress episode in %s", base)
		}
		if matches[2] != "" {
			lastEp, err = strconv.Atoi(matches[2])
			if err != nil {
				return 0, 0, 0, fmt.Errorf("invalid anime progress last episode in %s", base)
			}
		}
		return season, firstEp, lastEp, nil
	}

	if matches := animeBareEpPattern.FindStringSubmatch(base); matches != nil {
		firstEp, err = strconv.Atoi(matches[1])
		if err != nil {
			return 0, 0, 0, fmt.Errorf("invalid bare episode in %s", base)
		}
		if matches[2] != "" {
			lastEp, err = strconv.Atoi(matches[2])
			if err != nil {
				return 0, 0, 0, fmt.Errorf("invalid bare episode range in %s", base)
			}
		}
		return season, firstEp, lastEp, nil
	}

	if matches := animeHashEpPattern.FindStringSubmatch(base); matches != nil {
		firstEp, err = strconv.Atoi(matches[1])
		if err != nil {
			return 0, 0, 0, fmt.Errorf("invalid hash episode in %s", base)
		}
		if matches[2] != "" {
			lastEp, err = strconv.Atoi(matches[2])
			if err != nil {
				return 0, 0, 0, fmt.Errorf("invalid hash episode range in %s", base)
			}
		}
		return season, firstEp, lastEp, nil
	}

	if matches := animeSpecialEpPattern.FindStringSubmatch(base); matches != nil {
		firstEp, err = strconv.Atoi(matches[1])
		if err != nil {
			return 0, 0, 0, fmt.Errorf("invalid special episode in %s", base)
		}
		return season, firstEp, 0, nil
	}

	if matches := animePartPattern.FindStringSubmatch(base); matches != nil {
		firstEp = romanToInt(matches[1])
		if firstEp <= 0 {
			return 0, 0, 0, fmt.Errorf("invalid part number in %s", base)
		}
		return season, firstEp, 0, nil
	}

	if matches := animeDottedEpPattern.FindStringSubmatch(base); matches != nil {
		firstEp, err = strconv.Atoi(matches[1])
		if err != nil || firstEp <= 0 {
			return 0, 0, 0, fmt.Errorf("invalid dotted episode in %s", base)
		}
		return season, firstEp, 0, nil
	}

	return 0, 0, 0, fmt.Errorf("no anime episode marker found in %s", base)
}

func romanToInt(s string) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	vals := map[byte]int{'I': 1, 'V': 5, 'X': 10, 'L': 50, 'C': 100}
	s = strings.ToUpper(s)
	total := 0
	for i := 0; i < len(s); i++ {
		cur, ok := vals[s[i]]
		if !ok {
			return 0
		}
		if i+1 < len(s) {
			if next, ok2 := vals[s[i+1]]; ok2 && next > cur {
				total -= cur
				continue
			}
		}
		total += cur
	}
	return total
}

func deriveAnimeSeason(path string) int {
	if animeSingleSeasonPattern.MatchString(path) {
		return 1
	}
	matches := animeSeasonPattern.FindStringSubmatch(path)
	if len(matches) < 2 || matches[1] == "" {
		return 1
	}
	season, err := strconv.Atoi(matches[1])
	if err != nil || season <= 0 {
		return 1
	}
	return season
}

// findCompanionSubtitles returns subtitle files in the same directory whose
// stem matches or extends the video file stem (e.g. "movie.en.srt").
func findCompanionSubtitles(videoPath string, log logger.Logger) []string {
	dir := filepath.Dir(videoPath)
	stem := strings.TrimSuffix(filepath.Base(videoPath), filepath.Ext(videoPath))

	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Warn().Err(err).Str("dir", dir).Msg("internal engine: cannot read dir for companion subtitles")
		return nil
	}

	var subs []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		origExt := filepath.Ext(name)
		if !subtitleExtensions[strings.ToLower(origExt)] {
			continue
		}
		subStem := strings.TrimSuffix(name, origExt)
		if subStem == stem || strings.HasPrefix(subStem, stem+".") {
			subs = append(subs, filepath.Join(dir, name))
		}
	}
	return subs
}

// subtitleTargetName computes the destination path for a subtitle companion,
// preserving any language/flag suffix (e.g. ".en", ".forced").
func subtitleTargetName(videoTarget, videoSource, subSource string) string {
	videoSourceStem := strings.TrimSuffix(filepath.Base(videoSource), filepath.Ext(videoSource))
	subName := filepath.Base(subSource)
	subExt := filepath.Ext(subName)
	subStem := strings.TrimSuffix(subName, subExt)

	extra := ""
	if strings.HasPrefix(subStem, videoSourceStem) {
		extra = strings.TrimPrefix(subStem, videoSourceStem) // e.g. ".en"
	}
	videoTargetStem := strings.TrimSuffix(filepath.Base(videoTarget), filepath.Ext(videoTarget))
	return filepath.Join(filepath.Dir(videoTarget), videoTargetStem+extra+subExt)
}

func applyAction(action domain.Action, conflict, source, target string) (string, error) {
	finalTarget, skipped, err := resolveTarget(target, conflict)
	if err != nil {
		return "", err
	}
	if skipped {
		return fmt.Sprintf("SKIP %s -> %s", source, finalTarget), nil
	}
	if action == domain.ActionTest {
		return fmt.Sprintf("TEST %s -> %s", source, finalTarget), nil
	}

	if err := os.MkdirAll(filepath.Dir(finalTarget), 0755); err != nil {
		return "", fmt.Errorf("mkdir %s: %w", filepath.Dir(finalTarget), err)
	}

	switch action {
	case domain.ActionMove:
		if err := moveFile(source, finalTarget); err != nil {
			return "", err
		}
	case domain.ActionCopy:
		if err := copyFile(source, finalTarget); err != nil {
			return "", err
		}
	case domain.ActionSymlink:
		if err := os.Symlink(source, finalTarget); err != nil {
			return "", fmt.Errorf("symlink %s -> %s: %w", source, finalTarget, err)
		}
	case domain.ActionHardlink:
		if err := os.Link(source, finalTarget); err != nil {
			return "", fmt.Errorf("hardlink %s -> %s: %w", source, finalTarget, err)
		}
	default:
		return "", fmt.Errorf("unsupported action %q", action)
	}
	return fmt.Sprintf("%s %s -> %s", strings.ToUpper(string(action)), source, finalTarget), nil
}

func resolveTarget(target, conflict string) (string, bool, error) {
	_, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return target, false, nil
		}
		return "", false, err
	}

	switch conflict {
	case "skip":
		return target, true, nil
	case "replace":
		if err := os.Remove(target); err != nil {
			return "", false, fmt.Errorf("remove existing %s: %w", target, err)
		}
		return target, false, nil
	case "index", "auto":
		indexed, err := nextIndexedPath(target)
		if err != nil {
			return "", false, err
		}
		return indexed, false, nil
	case "fail":
		return "", false, fmt.Errorf("target exists: %s", target)
	default:
		return "", false, fmt.Errorf("unsupported conflict mode %q", conflict)
	}
}

func nextIndexedPath(target string) (string, error) {
	dir := filepath.Dir(target)
	ext := filepath.Ext(target)
	base := strings.TrimSuffix(filepath.Base(target), ext)
	for i := 2; i <= 100; i++ {
		candidate := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("could not find unused index for %s after 100 attempts", filepath.Base(target))
}

func moveFile(source, target string) error {
	err := os.Rename(source, target)
	if err == nil {
		return nil
	}
	// Only fall back to copy+delete for cross-device moves; all other errors propagate.
	var linkErr *os.LinkError
	if !errors.As(err, &linkErr) || !errors.Is(linkErr.Err, syscall.EXDEV) {
		return fmt.Errorf("rename %s -> %s: %w", source, target, err)
	}
	if err := copyFile(source, target); err != nil {
		return err
	}
	if err := os.Remove(source); err != nil {
		return fmt.Errorf("remove source %s after cross-device move: %w", source, err)
	}
	return nil
}

func copyFile(source, target string) error {
	srcInfo, err := os.Stat(source)
	if err != nil {
		return fmt.Errorf("stat source %s: %w", source, err)
	}

	from, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open source %s: %w", source, err)
	}
	defer from.Close()

	// Write to a temp file in the target directory, then rename atomically.
	// This prevents a partially-written target if the process is interrupted.
	tmp, err := os.CreateTemp(filepath.Dir(target), ".tmp-copy-*")
	if err != nil {
		return fmt.Errorf("create temp for %s: %w", target, err)
	}
	tmpName := tmp.Name()

	if _, err := io.Copy(tmp, from); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("copy %s -> tmp: %w", source, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("close temp for %s: %w", target, err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("rename temp to %s: %w", target, err)
	}
	if err := os.Chmod(target, srcInfo.Mode()); err != nil {
		return fmt.Errorf("chmod %s: %w", target, err)
	}
	if sys, ok := srcInfo.Sys().(*syscall.Stat_t); ok {
		_ = os.Lchown(target, int(sys.Uid), int(sys.Gid))
	}
	return nil
}

func isVideoFile(path string) bool {
	return videoExtensions[strings.ToLower(filepath.Ext(path))]
}

func sanitizeName(s string) string {
	replacer := strings.NewReplacer(":", " ", "/", " ", "\\", " ")
	s = replacer.Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimSpace(s)
}

func appendResult(result *domain.FileBotResult, success string, err error) {
	if success != "" {
		result.Successes = append(result.Successes, success)
	}
	if err != nil {
		result.Errors = append(result.Errors, err.Error())
	}
}
