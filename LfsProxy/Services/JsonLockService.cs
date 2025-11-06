using System.Collections.Concurrent;
using System.Text.Json;
using LfsProxy.Models;
using Microsoft.Extensions.Options;

namespace LfsProxy.Services;

public enum UnlockResult
{
    Success,
    NotOwner,
    NotFound
}

public class JsonLockService
{
    private static readonly ConcurrentDictionary<string, SemaphoreSlim> FileSemaphores = new();
    private readonly ILogger<JsonLockService> _logger;
    private readonly string _storagePath;

    public JsonLockService(IOptions<LfsConfig> options, ILogger<JsonLockService> logger)
    {
        _storagePath = options.Value.StoragePath;
        _logger = logger;
        if (!Directory.Exists(_storagePath)) Directory.CreateDirectory(_storagePath);
    }

    private string GetLockFilePath(string repositoryPath)
    {
        var safeFileName = $"{repositoryPath.Replace('/', '_')}.json";
        return Path.Combine(_storagePath, safeFileName);
    }

    private SemaphoreSlim GetSemaphoreForFile(string filePath)
    {
        return FileSemaphores.GetOrAdd(filePath, _ => new SemaphoreSlim(1, 1));
    }


    public async Task<List<FileLock>> GetAllLocksByRepositoryAsync(string repositoryPath)
    {
        var lockFilePath = GetLockFilePath(repositoryPath);
        var semaphore = GetSemaphoreForFile(lockFilePath);

        await semaphore.WaitAsync();
        try
        {
            return await ReadLocksFromFileAsync(lockFilePath);
        }
        finally
        {
            semaphore.Release();
        }
    }

    /// <summary>
    ///     异步获取指定仓库的分页锁列表。
    /// </summary>
    /// <param name="repositoryPath">仓库路径。</param>
    /// <param name="cursor">分页光标，通常是下一页的起始索引。</param>
    /// <param name="limit">每页的项目数量。</param>
    /// <returns>包含当前页锁列表和下一页光标的元组。</returns>
    public async Task<(List<FileLock> Locks, string? NextCursor)> GetPaginatedLocksAsync(string repositoryPath,
        string? cursor, int limit)
    {
        var allLocks = await GetAllLocksByRepositoryAsync(repositoryPath);

        int.TryParse(cursor, out var startIndex);
        if (startIndex < 0) startIndex = 0;

        var page = allLocks.Skip(startIndex).Take(limit).ToList();

        string? nextCursor = null;
        if (startIndex + page.Count < allLocks.Count) nextCursor = (startIndex + page.Count).ToString();

        return (page, nextCursor);
    }

    /// <summary>
    ///     异步为指定文件创建锁。
    /// </summary>
    /// <param name="repositoryPath">仓库路径。</param>
    /// <param name="path">要锁定的文件路径。</param>
    /// <param name="ownerId">所有者的唯一ID。</param>
    /// <param name="ownerName">所有者的名称。</param>
    /// <returns>一个元组，包含新创建的锁（如果成功）或已存在的锁（如果文件已被锁定）。</returns>
    public async Task<(FileLock? newLock, FileLock? existingLock)> CreateLockAsync(string repositoryPath, string path,
        string ownerId, string ownerName)
    {
        var lockFilePath = GetLockFilePath(repositoryPath);
        var semaphore = GetSemaphoreForFile(lockFilePath);

        await semaphore.WaitAsync();
        try
        {
            var locks = await ReadLocksFromFileAsync(lockFilePath);
            var existingLock = locks.FirstOrDefault(l => l.Path == path);

            if (existingLock != null) return (null, existingLock);

            var newLock = new FileLock
            {
                Path = path,
                Repository = repositoryPath,
                OwnerId = ownerId,
                OwnerName = ownerName
            };

            locks.Add(newLock);
            await WriteLocksToFileAsync(lockFilePath, locks);

            return (newLock, null);
        }
        finally
        {
            semaphore.Release();
        }
    }

    public async Task<(FileLock? lockObject, UnlockResult result)> UnlockAsync(string repositoryPath, string lockId,
        string ownerId, bool force)
    {
        var lockFilePath = GetLockFilePath(repositoryPath);
        var semaphore = GetSemaphoreForFile(lockFilePath);

        await semaphore.WaitAsync();
        try
        {
            var locks = await ReadLocksFromFileAsync(lockFilePath);
            var lockToUnlock = locks.FirstOrDefault(l => l.Id == lockId);

            if (lockToUnlock == null) return (null, UnlockResult.NotFound);

            if (!force && lockToUnlock.OwnerId != ownerId) return (lockToUnlock, UnlockResult.NotOwner);

            locks.Remove(lockToUnlock);
            await WriteLocksToFileAsync(lockFilePath, locks);

            return (lockToUnlock, UnlockResult.Success);
        }
        finally
        {
            semaphore.Release();
        }
    }

    private async Task<List<FileLock>> ReadLocksFromFileAsync(string filePath)
    {
        if (!File.Exists(filePath)) return [];

        try
        {
            var json = await File.ReadAllTextAsync(filePath);
            return JsonSerializer.Deserialize<List<FileLock>>(json) ?? [];
        }
        catch (Exception ex)
        {
            _logger.LogError(ex, "无法读取或反序列化锁文件: {FilePath}", filePath);
            return [];
        }
    }

    private static async Task WriteLocksToFileAsync(string filePath, List<FileLock> locks)
    {
        var options = new JsonSerializerOptions { WriteIndented = true };
        var json = JsonSerializer.Serialize(locks, options);
        await File.WriteAllTextAsync(filePath, json);
    }
}