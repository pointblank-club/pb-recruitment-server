package controllers

import (
	"app/internal/common"
	"app/internal/models"
	"app/internal/models/dto"
	"app/internal/services"
	"app/internal/stores"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
)

type contestUpdateTestStore struct {
	submissionContestStore
	updated *models.Contest
}

func (s *contestUpdateTestStore) UpdateContest(_ context.Context, contest *models.Contest) error {
	s.updated = contest
	return nil
}

func TestUpdateContestStartTime(t *testing.T) {
	now := time.Now().UnixMilli()
	for _, tc := range []struct {
		name                 string
		start, end, newStart int64
		want                 int
	}{
		{"running postponed", now - 120_000, now + 60_000, now + 120_000, http.StatusConflict},
		{"running moved earlier", now - 120_000, now + 60_000, now - 180_000, http.StatusConflict},
		{"ended postponed", now - 120_000, now - 60_000, now + 120_000, http.StatusConflict},
		{"running extended", now - 120_000, now + 60_000, now - 120_000, http.StatusOK},
		{"ended extended", now - 120_000, now - 60_000, now - 120_000, http.StatusOK},
		{"upcoming rescheduled", now + 60_000, now + 120_000, now + 180_000, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contestStore := &contestUpdateTestStore{submissionContestStore: submissionContestStore{
				contest: models.Contest{ID: "contest", StartTime: tc.start, EndTime: tc.end},
			}}
			controller := NewContestController(services.NewContestService(&stores.Storage{Contests: contestStore}, nil), nil)
			recorder := httptest.NewRecorder()
			ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPut, "/admin/contest/contest", nil), recorder)
			ctx.SetParamNames("id")
			ctx.SetParamValues("contest")
			req := &dto.UpsertContestRequest{Name: "Contest", StartTime: tc.newStart, EndTime: now + 300_000}
			ctx.Set(common.VALIDATED_REQUEST_BODY, req)
			if err := controller.HandleUpdateContest(ctx); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != tc.want {
				t.Fatalf("HTTP %d %s, want %d", recorder.Code, recorder.Body.String(), tc.want)
			}
			if tc.want == http.StatusConflict {
				if contestStore.updated != nil || !strings.Contains(recorder.Body.String(), "start time cannot be changed") {
					t.Fatalf("rejected update reached store or response missing reason: %s", recorder.Body.String())
				}
			} else if contestStore.updated == nil || contestStore.updated.StartTime != req.StartTime || contestStore.updated.EndTime != req.EndTime {
				t.Fatalf("update not saved: %+v", contestStore.updated)
			}
		})
	}
}

func TestProblemMutationsAfterStart(t *testing.T) {
	now := time.Now().UnixMilli()
	for _, end := range []int64{now + 60_000, now - 60_000} {
		for _, action := range []string{"update", "delete"} {
			t.Run(action+"/"+time.UnixMilli(end).Format(time.RFC3339), func(t *testing.T) {
				storage := &stores.Storage{Contests: submissionContestStore{contest: models.Contest{StartTime: now - 120_000, EndTime: end}}}
				controller := NewContestController(services.NewContestService(storage, nil), nil)
				recorder := httptest.NewRecorder()
				ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPut, "/admin/contest/problem/problem", nil), recorder)
				ctx.SetParamNames("contestid", "problemid")
				ctx.SetParamValues("contest", "problem")
				ctx.Set(common.VALIDATED_REQUEST_BODY, &dto.CreateProblemRequest{Type: models.MCQ, Answer: []int{0}, Options: []string{"a", "b"}})
				handler := controller.HandleUpdateProblem
				if action == "delete" {
					handler = controller.HandleDeleteProblem
				}
				if err := handler(ctx); err != nil {
					t.Fatal(err)
				}
				if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), common.ErrProblemsLocked.Error()) {
					t.Fatalf("HTTP %d %s", recorder.Code, recorder.Body.String())
				}
			})
		}
	}
}

func TestProblemInvalidAnswerResponse(t *testing.T) {
	controller := NewContestController(services.NewContestService(nil, nil), nil)
	for _, action := range []string{"create", "update"} {
		t.Run(action, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/admin/contest/problem", nil), recorder)
			ctx.SetParamNames("contestid", "problemid")
			ctx.SetParamValues("contest", "problem")
			ctx.Set(common.VALIDATED_REQUEST_BODY, &dto.CreateProblemRequest{Type: models.MCQ, Answer: []int{7}, Options: []string{"a", "b"}})
			handler := controller.HandleCreateProblem
			if action == "update" {
				handler = controller.HandleUpdateProblem
			}
			if err := handler(ctx); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("HTTP %d %s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

type mockRankingStore struct {
	consolidateFunc func(ctx context.Context, contestID string, regrade bool, force bool) (*dto.ConsolidationResponse, error)
	updateFunc      func(ctx context.Context, contestID, userID string, req *dto.UpdateLeaderboardUserRequest) error
	leaderboardFunc func(ctx context.Context, contestID string, page int) (*dto.GetLeaderboardResponse, error)
	setFrozenErr    error
}

func (m *mockRankingStore) ConsolidateContest(ctx context.Context, contestID string, regrade bool, force bool) (*dto.ConsolidationResponse, error) {
	if m.consolidateFunc != nil {
		return m.consolidateFunc(ctx, contestID, regrade, force)
	}
	return nil, nil
}

func (m *mockRankingStore) UpdateLeaderboardUser(ctx context.Context, contestID, userID string, req *dto.UpdateLeaderboardUserRequest) error {
	if m.updateFunc != nil {
		return m.updateFunc(ctx, contestID, userID, req)
	}
	return nil
}

func (m *mockRankingStore) GetLeaderboard(ctx context.Context, contestID string, page int) (*dto.GetLeaderboardResponse, error) {
	if m.leaderboardFunc != nil {
		return m.leaderboardFunc(ctx, contestID, page)
	}
	return nil, nil
}

func (m *mockRankingStore) InvalidateCache(contestID string) {}

func (m *mockRankingStore) GetLiveLeaderboard(ctx context.Context, contestID string, page int, mcqCutoff int64) (*dto.GetLeaderboardResponse, error) {
	return m.GetLeaderboard(ctx, contestID, page)
}

func (m *mockRankingStore) GetLeaderboardFreezeStatus(context.Context, string) (bool, error) {
	return false, nil
}

func (m *mockRankingStore) GetFrozenLeaderboard(context.Context, string, int) (*dto.GetLeaderboardResponse, error) {
	return nil, nil
}

func (m *mockRankingStore) SetLeaderboardFrozen(context.Context, string, bool, *int64) error {
	return m.setFrozenErr
}

func TestSetLeaderboardFreezeStatusConflict(t *testing.T) {
	storage := &stores.Storage{
		Contests: submissionContestStore{contest: models.Contest{ID: "cid", StartTime: 1, EndTime: time.Now().Add(-time.Minute).UnixMilli()}},
		Rankings: &mockRankingStore{setFrozenErr: common.ErrLeaderboardFreezeInProgress},
	}
	controller := NewContestController(services.NewContestService(storage, nil), nil)
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPut, "/admin/contest/cid/leaderboard-freeze", nil), recorder)
	ctx.SetParamNames("id")
	ctx.SetParamValues("cid")
	frozen := true
	ctx.Set(common.VALIDATED_REQUEST_BODY, &dto.SetLeaderboardFreezeRequest{Frozen: &frozen})

	if err := controller.SetLeaderboardFreezeStatus(ctx); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), common.ErrLeaderboardFreezeInProgress.Error()) {
		t.Fatalf("HTTP %d %s, want 409 with the retry message", recorder.Code, recorder.Body.String())
	}
}

func TestHandleConsolidateContest(t *testing.T) {
	t.Run("success with regrade", func(t *testing.T) {
		var calledContestID string
		var calledRegrade bool
		var calledForce bool
		rankStore := &mockRankingStore{
			consolidateFunc: func(_ context.Context, contestID string, regrade bool, force bool) (*dto.ConsolidationResponse, error) {
				calledContestID = contestID
				calledRegrade = regrade
				calledForce = force
				return &dto.ConsolidationResponse{
					ContestID:          contestID,
					MCQsGraded:         3,
					ParticipantsRanked: 10,
					ProcessedAt:        123456789,
					Status:             "success",
				}, nil
			},
		}
		controller := NewContestController(services.NewContestService(&stores.Storage{Rankings: rankStore}, nil), nil)
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/contest/cid-123/consolidate?regrade=true&force=true", nil)
		ctx := echo.New().NewContext(req, recorder)
		ctx.SetParamNames("id")
		ctx.SetParamValues("cid-123")

		if err := controller.HandleConsolidateContest(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusOK {
			t.Fatalf("HTTP %d, want 200", recorder.Code)
		}
		if calledContestID != "cid-123" || !calledRegrade || !calledForce {
			t.Errorf("called with %s, regrade=%v, force=%v; want cid-123, true, true", calledContestID, calledRegrade, calledForce)
		}
		if !strings.Contains(recorder.Body.String(), `"status":"success"`) {
			t.Errorf("unexpected body: %s", recorder.Body.String())
		}
	})

	t.Run("missing contest id", func(t *testing.T) {
		controller := NewContestController(services.NewContestService(nil, nil), nil)
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/contest//consolidate", nil)
		ctx := echo.New().NewContext(req, recorder)
		if err := controller.HandleConsolidateContest(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("HTTP %d, want 400", recorder.Code)
		}
	})

	t.Run("contest not found", func(t *testing.T) {
		rankStore := &mockRankingStore{
			consolidateFunc: func(_ context.Context, _ string, _ bool, _ bool) (*dto.ConsolidationResponse, error) {
				return nil, common.ContestNotFoundError
			},
		}
		controller := NewContestController(services.NewContestService(&stores.Storage{Rankings: rankStore}, nil), nil)
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/contest/missing/consolidate", nil)
		ctx := echo.New().NewContext(req, recorder)
		ctx.SetParamNames("id")
		ctx.SetParamValues("missing")

		if err := controller.HandleConsolidateContest(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("HTTP %d, want 404", recorder.Code)
		}
	})

	t.Run("conflict contest not closed", func(t *testing.T) {
		rankStore := &mockRankingStore{
			consolidateFunc: func(_ context.Context, _ string, _ bool, _ bool) (*dto.ConsolidationResponse, error) {
				return nil, common.ErrContestNotClosed
			},
		}
		controller := NewContestController(services.NewContestService(&stores.Storage{Rankings: rankStore}, nil), nil)
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/contest/cid-123/consolidate", nil)
		ctx := echo.New().NewContext(req, recorder)
		ctx.SetParamNames("id")
		ctx.SetParamValues("cid-123")

		if err := controller.HandleConsolidateContest(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusConflict {
			t.Fatalf("HTTP %d, want 409", recorder.Code)
		}
	})

	t.Run("conflict pending submissions", func(t *testing.T) {
		rankStore := &mockRankingStore{
			consolidateFunc: func(_ context.Context, _ string, _ bool, _ bool) (*dto.ConsolidationResponse, error) {
				return nil, common.ErrPendingSubmissionsExist
			},
		}
		controller := NewContestController(services.NewContestService(&stores.Storage{Rankings: rankStore}, nil), nil)
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/contest/cid-123/consolidate", nil)
		ctx := echo.New().NewContext(req, recorder)
		ctx.SetParamNames("id")
		ctx.SetParamValues("cid-123")

		if err := controller.HandleConsolidateContest(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusConflict {
			t.Fatalf("HTTP %d, want 409", recorder.Code)
		}
	})

	t.Run("internal server error", func(t *testing.T) {
		rankStore := &mockRankingStore{
			consolidateFunc: func(_ context.Context, _ string, _ bool, _ bool) (*dto.ConsolidationResponse, error) {
				return nil, errors.New("db query failed")
			},
		}
		controller := NewContestController(services.NewContestService(&stores.Storage{Rankings: rankStore}, nil), nil)
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/contest/cid-123/consolidate", nil)
		ctx := echo.New().NewContext(req, recorder)
		ctx.SetParamNames("id")
		ctx.SetParamValues("cid-123")

		if err := controller.HandleConsolidateContest(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("HTTP %d, want 500", recorder.Code)
		}
	})
}

type visibilityProblemStore struct {
	*stores.ProblemStore
}

type visibilitySubmissionStore struct {
	*stores.SubmissionStore
}

func (visibilitySubmissionStore) GetUserProblemProgress(context.Context, string, string) (map[string]string, error) {
	return map[string]string{"prob-1": "solved"}, nil
}

func (visibilityProblemStore) GetProblemList(context.Context, string) ([]dto.ProblemOverview, error) {
	return []dto.ProblemOverview{{ID: "prob-1", Name: "Problem 1", Score: 10, Type: "code"}}, nil
}

func (visibilityProblemStore) GetProblem(context.Context, string, string) (*dto.GetProblemStatementResponse, error) {
	return &dto.GetProblemStatementResponse{ProblemID: "prob-1", Name: "Problem 1", Score: 10, Type: models.Code}, nil
}

type progressResponseStore struct {
	visibilitySubmissionStore
	requested []string
}

func (s *progressResponseStore) GetUserProblemProgress(_ context.Context, userID, contestID string) (map[string]string, error) {
	s.requested = append(s.requested, userID+":"+contestID)
	switch userID {
	case "user-1":
		return map[string]string{"prob-1": "solved"}, nil
	case "user-2":
		return map[string]string{"prob-1": "failed"}, nil
	default:
		return map[string]string{}, nil
	}
}

func TestProblemOverviewProgressResponse(t *testing.T) {
	progress := &progressResponseStore{}
	storage := &stores.Storage{
		SEB:         browserSessionTestStore{},
		Contests:    submissionContestStore{contest: models.Contest{ID: "contest", StartTime: 1, EndTime: time.Now().Add(-time.Minute).UnixMilli()}},
		Problems:    visibilityProblemStore{},
		Submissions: progress,
	}
	controller := NewContestController(services.NewContestService(storage, nil), nil)
	for _, tc := range []struct {
		name, userID, want string
		includeProgress    bool
	}{
		{"first account", "user-1", "solved", true},
		{"second account", "user-2", "failed", true},
		{"no attempts", "user-3", "unsolved", true},
		{"guest", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/contests/contest/problems", nil), recorder)
			ctx.SetParamNames("id")
			ctx.SetParamValues("contest")
			if tc.userID != "" {
				ctx.Set(common.AUTH_USER_ID, tc.userID)
			}
			if err := controller.GetContestProblemsList(ctx); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != http.StatusOK || recorder.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("HTTP %d, Cache-Control %q: %s", recorder.Code, recorder.Header().Get("Cache-Control"), recorder.Body.String())
			}
			var body []map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body) != 1 {
				t.Fatalf("problem list %s: %v", recorder.Body.String(), err)
			}
			got, present := body[0]["progress"]
			if present != tc.includeProgress || (present && got != tc.want) {
				t.Fatalf("progress = %v (present %v), want %q (present %v)", got, present, tc.want, tc.includeProgress)
			}
		})
	}
	if got, want := strings.Join(progress.requested, ","), "user-1:contest,user-2:contest,user-3:contest"; got != want {
		t.Fatalf("progress lookups = %q, want %q", got, want)
	}
}

func TestProblemVisibilityBeforeStartAndRegistration(t *testing.T) {
	now := time.Now().UnixMilli()
	tests := []struct {
		name       string
		start, end int64
		registered bool
		lookupErr  error
		wantCode   int
	}{
		{
			name:       "upcoming contest - hidden before start",
			start:      now + 60_000,
			end:        now + 120_000,
			registered: true,
			wantCode:   http.StatusForbidden,
		},
		{
			name:       "unregistered user - forbidden",
			start:      now - 60_000,
			end:        now + 60_000,
			registered: false,
			wantCode:   http.StatusForbidden,
		},
		{
			name:       "running contest and registered - visible",
			start:      now - 60_000,
			end:        now + 60_000,
			registered: true,
			wantCode:   http.StatusOK,
		},
		{
			name:       "ended contest and registered - visible",
			start:      now - 120_000,
			end:        now - 60_000,
			registered: true,
			wantCode:   http.StatusOK,
		},
		{
			name:      "contest not found - 404",
			lookupErr: common.ContestNotFoundError,
			wantCode:  http.StatusNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			storage := &stores.Storage{SEB: browserSessionTestStore{},
				Contests: submissionContestStore{
					contest:    models.Contest{ID: "contest", StartTime: tc.start, EndTime: tc.end},
					registered: tc.registered,
					err:        tc.lookupErr,
				},
				Problems:    visibilityProblemStore{},
				Submissions: visibilitySubmissionStore{},
			}
			controller := NewContestController(services.NewContestService(storage, nil), nil)

			// Test problem list endpoint
			{
				recorder := httptest.NewRecorder()
				ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/contests/contest/problems", nil), recorder)
				ctx.SetParamNames("id")
				ctx.SetParamValues("contest")
				ctx.Set(common.AUTH_USER_ID, "user-1")

				if err := controller.GetContestProblemsList(ctx); err != nil {
					t.Fatal(err)
				}
				if recorder.Code != tc.wantCode {
					t.Errorf("GetContestProblemsList HTTP %d, want %d", recorder.Code, tc.wantCode)
				}
			}

			// Test problem statement endpoint
			{
				recorder := httptest.NewRecorder()
				ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/contests/contest/problems/prob-1", nil), recorder)
				ctx.SetParamNames("id", "problem_id")
				ctx.SetParamValues("contest", "prob-1")
				ctx.Set(common.AUTH_USER_ID, "user-1")

				if err := controller.GetContestProblem(ctx); err != nil {
					t.Fatal(err)
				}
				if recorder.Code != tc.wantCode {
					t.Errorf("GetContestProblem HTTP %d, want %d", recorder.Code, tc.wantCode)
				}
			}
		})
	}
}

func TestHandleUpdateLeaderboardUser(t *testing.T) {
	t.Run("success update user", func(t *testing.T) {
		var calledContestID, calledUserID string
		var calledReq *dto.UpdateLeaderboardUserRequest
		rankStore := &mockRankingStore{
			updateFunc: func(_ context.Context, contestID, userID string, req *dto.UpdateLeaderboardUserRequest) error {
				calledContestID = contestID
				calledUserID = userID
				calledReq = req
				return nil
			},
		}
		controller := NewContestController(services.NewContestService(&stores.Storage{Rankings: rankStore}, nil), nil)
		recorder := httptest.NewRecorder()
		body := `{"hidden": true}`
		req := httptest.NewRequest(http.MethodPut, "/admin/cid-123/leaderboard/uid-456", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		ctx := echo.New().NewContext(req, recorder)
		ctx.SetParamNames("contestid", "userid")
		ctx.SetParamValues("cid-123", "uid-456")

		if err := controller.HandleUpdateLeaderboardUser(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusOK {
			t.Fatalf("HTTP %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		if calledContestID != "cid-123" || calledUserID != "uid-456" || calledReq == nil || calledReq.Hidden == nil || !*calledReq.Hidden {
			t.Errorf("unexpected call args: contest=%s user=%s req=%+v", calledContestID, calledUserID, calledReq)
		}
	})

	t.Run("missing contest or user id", func(t *testing.T) {
		controller := NewContestController(services.NewContestService(nil, nil), nil)
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/admin//leaderboard/uid-456", strings.NewReader(`{"hidden": true}`))
		req.Header.Set("Content-Type", "application/json")
		ctx := echo.New().NewContext(req, recorder)
		ctx.SetParamNames("contestid", "userid")
		ctx.SetParamValues("", "uid-456")

		if err := controller.HandleUpdateLeaderboardUser(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("HTTP %d, want 400", recorder.Code)
		}
	})

	t.Run("empty update fields", func(t *testing.T) {
		controller := NewContestController(services.NewContestService(nil, nil), nil)
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/admin/cid-123/leaderboard/uid-456", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		ctx := echo.New().NewContext(req, recorder)
		ctx.SetParamNames("contestid", "userid")
		ctx.SetParamValues("cid-123", "uid-456")

		if err := controller.HandleUpdateLeaderboardUser(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("HTTP %d, want 400", recorder.Code)
		}
	})

	t.Run("unregistered or nonexistent user returns 404", func(t *testing.T) {
		rankStore := &mockRankingStore{
			updateFunc: func(_ context.Context, contestID, userID string, req *dto.UpdateLeaderboardUserRequest) error {
				return common.UserNotRegisteredError
			},
		}
		controller := NewContestController(services.NewContestService(&stores.Storage{Rankings: rankStore}, nil), nil)
		recorder := httptest.NewRecorder()
		body := `{"disqualified": true}`
		req := httptest.NewRequest(http.MethodPut, "/admin/cid-123/leaderboard/unknown-user", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		ctx := echo.New().NewContext(req, recorder)
		ctx.SetParamNames("contestid", "userid")
		ctx.SetParamValues("cid-123", "unknown-user")

		if err := controller.HandleUpdateLeaderboardUser(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("HTTP %d, want 404: %s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("internal store error returns 500", func(t *testing.T) {
		rankStore := &mockRankingStore{
			updateFunc: func(_ context.Context, contestID, userID string, req *dto.UpdateLeaderboardUserRequest) error {
				return errors.New("db connection failed")
			},
		}
		controller := NewContestController(services.NewContestService(&stores.Storage{Rankings: rankStore}, nil), nil)
		recorder := httptest.NewRecorder()
		body := `{"hidden": true}`
		req := httptest.NewRequest(http.MethodPut, "/admin/cid-123/leaderboard/uid-456", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		ctx := echo.New().NewContext(req, recorder)
		ctx.SetParamNames("contestid", "userid")
		ctx.SetParamValues("cid-123", "uid-456")

		if err := controller.HandleUpdateLeaderboardUser(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("HTTP %d, want 500: %s", recorder.Code, recorder.Body.String())
		}
	})
}

func TestGetLeaderboardController(t *testing.T) {
	now := time.Now().UnixMilli()

	t.Run("returns 403 when contest is upcoming", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest: models.Contest{ID: "c1", StartTime: now + 60_000, EndTime: now + 120_000},
			},
			Rankings: &mockRankingStore{},
		}
		controller := NewContestController(services.NewContestService(storage, nil), nil)
		recorder := httptest.NewRecorder()
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/contests/c1/leaderboard", nil), recorder)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")

		if err := controller.GetLeaderboard(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("expected status 403, got %d: %s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("returns 404 when contest is not found", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{err: common.ContestNotFoundError},
			Rankings: &mockRankingStore{},
		}
		controller := NewContestController(services.NewContestService(storage, nil), nil)
		recorder := httptest.NewRecorder()
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/contests/c999/leaderboard", nil), recorder)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c999")

		if err := controller.GetLeaderboard(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("expected status 404, got %d: %s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("returns 200 with entries and headers when contest is running", func(t *testing.T) {
		rankStore := &mockRankingStore{
			leaderboardFunc: func(_ context.Context, contestID string, page int) (*dto.GetLeaderboardResponse, error) {
				return &dto.GetLeaderboardResponse{
					Entries:    []dto.LeaderboardEntry{},
					TotalCount: 5,
					TotalPages: 1,
					Page:       page,
				}, nil
			},
		}
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest: models.Contest{ID: "c1", StartTime: now - 60_000, EndTime: now + 60_000},
			},
			Rankings: rankStore,
		}
		controller := NewContestController(services.NewContestService(storage, nil), nil)
		recorder := httptest.NewRecorder()
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/contests/c1/leaderboard?page=1", nil), recorder)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")

		if err := controller.GetLeaderboard(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
		}
		if recorder.Header().Get("X-Total-Count") != "5" {
			t.Fatalf("expected X-Total-Count 5, got %s", recorder.Header().Get("X-Total-Count"))
		}
		if recorder.Header().Get("X-Total-Pages") != "1" {
			t.Fatalf("expected X-Total-Pages 1, got %s", recorder.Header().Get("X-Total-Pages"))
		}
	})

	t.Run("empty leaderboard sets total count 0 and total pages 1 with empty array", func(t *testing.T) {
		rankStore := &mockRankingStore{
			leaderboardFunc: func(_ context.Context, contestID string, page int) (*dto.GetLeaderboardResponse, error) {
				return &dto.GetLeaderboardResponse{
					Entries:    nil,
					TotalCount: 0,
					TotalPages: 0,
					Page:       page,
				}, nil
			},
		}
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest: models.Contest{ID: "c1", StartTime: now - 60_000, EndTime: now + 60_000},
			},
			Rankings: rankStore,
		}
		controller := NewContestController(services.NewContestService(storage, nil), nil)
		recorder := httptest.NewRecorder()
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/contests/c1/leaderboard", nil), recorder)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")

		if err := controller.GetLeaderboard(ctx); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d", recorder.Code)
		}
		if recorder.Header().Get("X-Total-Count") != "0" {
			t.Fatalf("expected X-Total-Count 0, got %s", recorder.Header().Get("X-Total-Count"))
		}
		if recorder.Header().Get("X-Total-Pages") != "1" {
			t.Fatalf("expected X-Total-Pages 1, got %s", recorder.Header().Get("X-Total-Pages"))
		}
		if strings.TrimSpace(recorder.Body.String()) != "[]" {
			t.Fatalf("expected empty array [], got %s", recorder.Body.String())
		}
	})

	t.Run("shows DSA scores to everyone and MCQ scores only to admins", func(t *testing.T) {
		rankStore := &mockRankingStore{
			leaderboardFunc: func(_ context.Context, _ string, _ int) (*dto.GetLeaderboardResponse, error) {
				return &dto.GetLeaderboardResponse{
					Entries: []dto.LeaderboardEntry{
						{UserID: "u1", ProblemScores: []dto.ProblemScore{{ProblemID: "private-mcq", Type: "mcq", Score: 10}, {ProblemID: "public-dsa", Type: "code", Score: 5}}},
					},
					TotalCount: 1,
					TotalPages: 1,
					Page:       0,
				}, nil
			},
		}

		// Non-admin request
		storageNonAdmin := &stores.Storage{
			Contests: submissionContestStore{contest: models.Contest{ID: "c1", StartTime: now - 60_000, EndTime: now + 60_000}},
			Rankings: rankStore,
			Admins:   mockAdminStore{isAdmin: false},
		}
		ctrlNonAdmin := NewContestController(services.NewContestService(storageNonAdmin, nil), nil)
		recNonAdmin := httptest.NewRecorder()
		ctxNonAdmin := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/contests/c1/leaderboard", nil), recNonAdmin)
		ctxNonAdmin.SetParamNames("id")
		ctxNonAdmin.SetParamValues("c1")
		ctxNonAdmin.Set(common.AUTH_USER_ID, "u1")

		if err := ctrlNonAdmin.GetLeaderboard(ctxNonAdmin); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(recNonAdmin.Body.String(), "public-dsa") || strings.Contains(recNonAdmin.Body.String(), "private-mcq") {
			t.Fatalf("expected only DSA scores for non-admin, got: %s", recNonAdmin.Body.String())
		}

		// Admin request
		storageAdmin := &stores.Storage{
			Contests: submissionContestStore{contest: models.Contest{ID: "c1", StartTime: now - 60_000, EndTime: now + 60_000}},
			Rankings: rankStore,
			Admins:   mockAdminStore{isAdmin: true},
		}
		ctrlAdmin := NewContestController(services.NewContestService(storageAdmin, nil), nil)
		recAdmin := httptest.NewRecorder()
		ctxAdmin := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/contests/c1/leaderboard", nil), recAdmin)
		ctxAdmin.SetParamNames("id")
		ctxAdmin.SetParamValues("c1")
		ctxAdmin.Set(common.AUTH_USER_ID, "admin1")

		if err := ctrlAdmin.GetLeaderboard(ctxAdmin); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(recAdmin.Body.String(), "public-dsa") || !strings.Contains(recAdmin.Body.String(), "private-mcq") {
			t.Fatalf("expected DSA and MCQ scores for admin, got: %s", recAdmin.Body.String())
		}
	})
}

type mockAdminStore struct {
	*stores.AdminStore
	isAdmin bool
}

func (m mockAdminStore) IsAdmin(ctx context.Context, userID string) (bool, error) {
	return m.isAdmin, nil
}

func TestEndContestSessionController(t *testing.T) {
	now := time.Now().UnixMilli()

	t.Run("successfully ends session when contest is open and registered", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest:    models.Contest{ID: "c1", StartTime: now - 60_000, EndTime: now + 60_000},
				registered: true,
			},
		}
		ctrl := NewContestController(services.NewContestService(storage, nil), nil)
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/end", nil)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.EndContestSession(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("expected HTTP 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns 403 when user is not registered", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest:    models.Contest{ID: "c1", StartTime: now - 60_000, EndTime: now + 60_000},
				registered: false,
			},
		}
		ctrl := NewContestController(services.NewContestService(storage, nil), nil)
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/end", nil)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.EndContestSession(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected HTTP 403, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns 403 when contest is not running", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest:    models.Contest{ID: "c1", StartTime: now - 120_000, EndTime: now - 60_000},
				registered: true,
			},
		}
		ctrl := NewContestController(services.NewContestService(storage, nil), nil)
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/end", nil)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.EndContestSession(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected HTTP 403, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns 404 when contest does not exist", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{
				err: common.ContestNotFoundError,
			},
		}
		ctrl := NewContestController(services.NewContestService(storage, nil), nil)
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/contests/nonexistent/end", nil)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("nonexistent")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.EndContestSession(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected HTTP 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestFeedbackEndpointProtection(t *testing.T) {
	now := time.Now().UnixMilli()

	validBody := `{
		"platform_smoothness": 5,
		"atmosphere_rating": 4,
		"difficulty_rating": 3,
		"responsiveness_rating": 4,
		"time_rating": 5,
		"thoughts_during_event": "Fun test",
		"final_feedback": "Great contest overall",
		"logistics_clarity": "Clear",
		"logistics_punctuality": "On time",
		"logistics_venue": "Good venue",
		"best_thing": "Challenging problems",
		"recommend_likelihood": "Highly likely",
		"convinced_reasons": ["Good problems", "Great platform"],
		"suggestions": "Keep it up"
	}`

	t.Run("rejects with 403 when candidate contest session is still active and contest is running", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest:        models.Contest{ID: "c1", StartTime: now - 100000, EndTime: now + 3600000},
				registered:     true,
				isSessionEnded: false,
			},
		}
		ctrl := NewContestController(services.NewContestService(storage, nil), nil)
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/feedback", strings.NewReader(validBody))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.SubmitFeedback(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected HTTP 403 Forbidden, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("allows submission with 201 when candidate session ended early", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest:        models.Contest{ID: "c1", StartTime: now - 100000, EndTime: now + 3600000},
				registered:     true,
				isSessionEnded: true,
			},
		}
		ctrl := NewContestController(services.NewContestService(storage, nil), nil)
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/feedback", strings.NewReader(validBody))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.SubmitFeedback(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected HTTP 201 Created, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("allows submission with 201 when text area questions (8, 11, 12) are empty or omitted", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest:        models.Contest{ID: "c1", StartTime: now - 7200000, EndTime: now - 100000},
				registered:     true,
				isSessionEnded: false,
			},
		}
		ctrl := NewContestController(services.NewContestService(storage, nil), nil)
		e := echo.New()
		bodyWithoutTextAreas := `{
			"platform_smoothness": 5,
			"atmosphere_rating": 4,
			"difficulty_rating": 3,
			"responsiveness_rating": 4,
			"time_rating": 5,
			"thoughts_during_event": "Fun test",
			"logistics_clarity": "Clear",
			"logistics_punctuality": "On time",
			"logistics_venue": "Good venue",
			"recommend_likelihood": "Highly likely",
			"convinced_reasons": ["Good problems", "Great platform"]
		}`
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/feedback", strings.NewReader(bodyWithoutTextAreas))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.SubmitFeedback(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected HTTP 201 Created, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("allows submission with 201 when contest deadline has passed", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest:        models.Contest{ID: "c1", StartTime: now - 7200000, EndTime: now - 100000},
				registered:     true,
				isSessionEnded: false,
			},
		}
		ctrl := NewContestController(services.NewContestService(storage, nil), nil)
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/feedback", strings.NewReader(validBody))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.SubmitFeedback(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected HTTP 201 Created, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns 409 when feedback has already been submitted", func(t *testing.T) {
		storage := &stores.Storage{
			Contests: submissionContestStore{
				contest:              models.Contest{ID: "c1", StartTime: now - 7200000, EndTime: now - 100000},
				registered:           true,
				hasSubmittedFeedback: true,
			},
		}
		ctrl := NewContestController(services.NewContestService(storage, nil), nil)
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/feedback", strings.NewReader(validBody))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.SubmitFeedback(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected HTTP 409 Conflict, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns 400 when payload is incomplete", func(t *testing.T) {
		ctrl := NewContestController(services.NewContestService(&stores.Storage{Contests: submissionContestStore{}}, nil), nil)
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/feedback", strings.NewReader(`{"platform_smoothness": 5}`))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.SubmitFeedback(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 Bad Request, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns 400 when text fields are whitespace only", func(t *testing.T) {
		ctrl := NewContestController(services.NewContestService(&stores.Storage{Contests: submissionContestStore{}}, nil), nil)
		e := echo.New()
		body := strings.Replace(validBody, `"Fun test"`, `"   "`, 1)
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/feedback", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.SubmitFeedback(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 Bad Request, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns 400 when other is selected without meaningful description", func(t *testing.T) {
		ctrl := NewContestController(services.NewContestService(&stores.Storage{Contests: submissionContestStore{}}, nil), nil)
		e := echo.New()
		body := strings.Replace(validBody, `"Fun test"`, `"Other"`, 1)
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/feedback", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.SubmitFeedback(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 Bad Request, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns 400 when reasons contain duplicate entries", func(t *testing.T) {
		ctrl := NewContestController(services.NewContestService(&stores.Storage{Contests: submissionContestStore{}}, nil), nil)
		e := echo.New()
		body := strings.Replace(validBody, `["Good problems", "Great platform"]`, `["Good problems", "Good problems"]`, 1)
		req := httptest.NewRequest(http.MethodPost, "/contests/c1/feedback", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		ctx := e.NewContext(req, rec)
		ctx.SetParamNames("id")
		ctx.SetParamValues("c1")
		ctx.Set(common.AUTH_USER_ID, "u1")

		if err := ctrl.SubmitFeedback(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 Bad Request, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}
