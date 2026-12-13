package db

// MediaMaxSize 中转媒体单文件上限(字节)
// PocketBase 的 FileField 没显式设 MaxSize 时默认只有 5MB,
// 所以 onebot_media.file 在迁移里显式写入这个值, 代码侧也按它预判。
const MediaMaxSize int64 = 100 << 20
